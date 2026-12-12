package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func decode(t *testing.T, body string) CoveragePredictionRequest {
	t.Helper()
	var r CoveragePredictionRequest
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return r
}

func TestDefaultsApplyOnlyToMissingFields(t *testing.T) {
	r := decode(t, `{"lat":45,"lon":6,"tx_power":20}`)
	want := defaultRequest()
	want.Lat, want.Lon, want.TxPower = 45, 6, 20
	if r != want {
		t.Fatalf("defaults not applied:\n got %+v\nwant %+v", r, want)
	}

	r = decode(t, `{"lat":45,"lon":6,"tx_power":20,"tx_gain":0,"rx_gain":0,"signal_threshold":0,
		"situation_fraction":0,"time_fraction":0,"fast_delta_h_every_n_points":0,"system_loss":0}`)
	if r.TxGain != 0 || r.RxGain != 0 || r.SignalThreshold != 0 || r.FastDeltaHEveryNPoints != 0 {
		t.Fatalf("explicit zeros overwritten: %+v", r)
	}
	err := r.Validate()
	if err == nil || !strings.Contains(err.Error(), "situation_fraction") || !strings.Contains(err.Error(), "time_fraction") {
		t.Fatalf("explicit zero fractions should fail validation, got %v", err)
	}

	r = decode(t, `{"lat":45,"lon":6,"tx_power":20,"antenna_pattern":null,"ground_dielectric":null}`)
	if r.AntennaPattern != "" || r.GroundDielectric != 15 {
		t.Fatalf("null should keep defaults: %+v", r)
	}
}

func TestValidate(t *testing.T) {
	valid := decode(t, `{"lat":45,"lon":6,"tx_power":-10}`)
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	cases := map[string]string{
		"lat":              `{"lat":91,"lon":6,"tx_power":20}`,
		"tx_power":         `{"lat":45,"lon":6,"tx_power":120}`,
		"frequency_mhz":    `{"lat":45,"lon":6,"tx_power":20,"frequency_mhz":10}`,
		"colormap":         `{"lat":45,"lon":6,"tx_power":20,"colormap":"nope"}`,
		"radio_climate":    `{"lat":45,"lon":6,"tx_power":20,"radio_climate":"arctic"}`,
		"antenna_rotation": `{"lat":45,"lon":6,"tx_power":20,"antenna_rotation":360}`,
	}
	for field, body := range cases {
		r := decode(t, body)
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: expected validation error, got %v", field, err)
		}
	}
	for _, name := range []string{"../etc/passwd", "a/b", "..", ".hidden", "x y"} {
		r := decode(t, `{"lat":45,"lon":6,"tx_power":20}`)
		r.AntennaPattern = name
		if err := r.Validate(); err == nil {
			t.Errorf("antenna_pattern %q accepted", name)
		}
	}
	r := decode(t, `{"lat":45,"lon":6,"tx_power":20,"antenna_pattern":"yagi_5el-2.4"}`)
	if err := r.Validate(); err != nil {
		t.Errorf("plain antenna name rejected: %v", err)
	}
}

func TestErpWatts(t *testing.T) {
	// 30 dBm + 2.14 dBi + 0 dBi - 0 dB loss = 32.14 dBm EIRP = 30 dBm ERP = 1 W.
	if got := erpWatts(30, 2.14, 0, 0); math.Abs(got-1) > 1e-9 {
		t.Fatalf("erpWatts = %v, want 1", got)
	}
	if got := erpWatts(30, 1.14, 3, 2); math.Abs(got-1) > 1e-9 {
		t.Fatalf("rx gain and loss not applied: %v", got)
	}
}

func TestCopernicusFilename(t *testing.T) {
	cases := []struct {
		lat, lon float64
		hd       bool
		want     string
	}{
		{45.5, 6.2, false, "Copernicus_DSM_COG_30_N45_00_E006_00_DEM.tif"},
		{-32.1, -69.5, true, "Copernicus_DSM_COG_10_S33_00_W070_00_DEM.tif"},
		{0, -0.5, false, "Copernicus_DSM_COG_30_N00_00_W001_00_DEM.tif"},
	}
	for _, c := range cases {
		if got := copernicusFilename(c.lat, c.lon, c.hd); got != c.want {
			t.Errorf("copernicusFilename(%v, %v) = %s, want %s", c.lat, c.lon, got, c.want)
		}
	}
}

func TestCalculateRequiredTerrainTiles(t *testing.T) {
	tiles := calculateRequiredTerrainTiles(45.5, 6.5, 1000, false)
	if len(tiles) != 1 || tiles[0] != "Copernicus_DSM_COG_30_N45_00_E006_00_DEM.tif" {
		t.Fatalf("small radius: %v", tiles)
	}

	// Near the antimeridian: tiles wrap to W180 instead of E180.
	tiles = calculateRequiredTerrainTiles(0.5, 179.9, 30000, false)
	joined := strings.Join(tiles, " ")
	if strings.Contains(joined, "E180") || strings.Contains(joined, "W181") || !strings.Contains(joined, "W180") {
		t.Fatalf("antimeridian not wrapped: %v", tiles)
	}

	// Near the pole: bounded (one row of 360 tiles at most per latitude), valid names only.
	tiles = calculateRequiredTerrainTiles(89.9, 0, 100000, false)
	if len(tiles) > 360*2 {
		t.Fatalf("too many tiles near the pole: %d", len(tiles))
	}
	re := regexp.MustCompile(`^Copernicus_DSM_COG_30_[NS]\d{2}_00_[EW]\d{3}_00_DEM\.tif$`)
	for _, tile := range tiles {
		if !re.MatchString(tile) || strings.Contains(tile, "N90") {
			t.Fatalf("invalid tile name %s", tile)
		}
	}
}

func TestNewUUIDIsV4(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	for range 100 {
		if id := newUUID(); !re.MatchString(id) {
			t.Fatalf("not a UUIDv4: %s", id)
		}
	}
}

func TestStoreTTLRefreshedOnUpdate(t *testing.T) {
	ts := &TaskStore{ttl: 50 * time.Millisecond, tasks: map[string]*Task{}}
	ts.Create("a")
	for range 4 {
		time.Sleep(20 * time.Millisecond)
		ts.Update("a", func(t *Task) { t.Progress++ })
	}
	if _, ok := ts.Get("a"); !ok {
		t.Fatal("task expired although it was updated")
	}
	time.Sleep(80 * time.Millisecond)
	if _, ok := ts.Get("a"); ok {
		t.Fatal("task should have expired")
	}
}

// fakeSplat is a Predictor driven by the test.
type fakeSplat struct {
	result  []byte
	err     error
	release chan struct{}
}

func (f *fakeSplat) CoveragePrediction(ctx context.Context, _ *CoveragePredictionRequest, progress func(int)) ([]byte, error) {
	progress(10)
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.result, f.err
}

func (f *fakeSplat) AntennaExists(name string) bool { return name == "known" }

func newTestServer(t *testing.T, p Predictor, maxQueued int) *httptest.Server {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h := NewHandler(ctx, &TaskStore{ttl: time.Minute, tasks: map[string]*Task{}}, p, maxQueued)
	srv := httptest.NewServer(newMux(h, filepath.Join(t.TempDir(), "missing-ui")))
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, srv *httptest.Server, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(srv.URL+"/predict", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func waitStatus(t *testing.T, srv *httptest.Server, id, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(srv.URL + "/status/" + id)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		resp.Body.Close()
		if m["status"] == want {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s never reached %s", id, want)
	return nil
}

const validBody = `{"lat":45,"lon":6,"tx_power":20}`

func TestHandlersCompletedFlow(t *testing.T) {
	srv := newTestServer(t, &fakeSplat{result: []byte("TIFF")}, 2)

	resp := post(t, srv, validBody)
	var created map[string]string
	json.NewDecoder(resp.Body).Decode(&created)
	id := created["task_id"]
	if resp.StatusCode != 200 || id == "" {
		t.Fatalf("predict: %d %v", resp.StatusCode, created)
	}

	if m := waitStatus(t, srv, id, StatusCompleted); m["progress"] != float64(100) {
		t.Fatalf("progress = %v", m["progress"])
	}

	res, err := http.Get(srv.URL + "/result/" + id)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.Header.Get("Content-Type") != "image/tiff" || string(data) != "TIFF" {
		t.Fatalf("result: %s %q", res.Header.Get("Content-Type"), data)
	}

	// Single consumption.
	res, _ = http.Get(srv.URL + "/result/" + id)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("second result fetch: %d", res.StatusCode)
	}
}

func TestHandlersFailedFlowExposesError(t *testing.T) {
	srv := newTestServer(t, &fakeSplat{err: errors.New("boom")}, 2)
	var created map[string]string
	json.NewDecoder(post(t, srv, validBody).Body).Decode(&created)
	if m := waitStatus(t, srv, created["task_id"], StatusFailed); m["error"] != "boom" {
		t.Fatalf("error not exposed: %v", m)
	}
}

func TestHandlersRejections(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := newTestServer(t, &fakeSplat{release: release}, 1)

	cases := map[string]string{
		"bad json":        `{`,
		"invalid":         `{"lat":100,"lon":6,"tx_power":20}`,
		"unknown antenna": `{"lat":45,"lon":6,"tx_power":20,"antenna_pattern":"nope"}`,
		"too large":       `{"lat":45,"lon":6,"tx_power":20,"colormap":"` + strings.Repeat("x", maxRequestBytes) + `"}`,
	}
	for name, body := range cases {
		if resp := post(t, srv, body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, resp.StatusCode)
		}
	}

	if resp := post(t, srv, validBody); resp.StatusCode != 200 {
		t.Fatalf("first task: %d", resp.StatusCode)
	}
	if resp := post(t, srv, validBody); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("queue full: expected 429, got %d", resp.StatusCode)
	}

	resp, _ := http.Get(srv.URL + "/status/unknown")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown task: %d", resp.StatusCode)
	}
}

func TestSpaFileServerHidesDirectories(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "assets"), 0755)
	os.WriteFile(filepath.Join(root, "index.html"), []byte("INDEX"), 0644)
	os.WriteFile(filepath.Join(root, "assets", "app.js"), []byte("JS"), 0644)
	srv := httptest.NewServer(spaFileServer(root))
	defer srv.Close()

	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("/"); code != 200 || body != "INDEX" {
		t.Errorf("/ -> %d %q", code, body)
	}
	if code, body := get("/assets/app.js"); code != 200 || body != "JS" {
		t.Errorf("asset -> %d %q", code, body)
	}
	if code, _ := get("/assets/"); code != 404 {
		t.Errorf("directory listing -> %d", code)
	}
	if code, body := get("/some/route"); code != 200 || body != "INDEX" {
		t.Errorf("SPA fallback -> %d %q", code, body)
	}
}

func TestCORS(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Origin", "https://a.example")

	rec := httptest.NewRecorder()
	corsMiddleware(nil, ok).ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS should be disabled by default")
	}

	rec = httptest.NewRecorder()
	corsMiddleware([]string{"https://a.example"}, ok).ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://a.example" || rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("allowed origin headers: %v", rec.Header())
	}

	rec = httptest.NewRecorder()
	corsMiddleware([]string{"https://b.example"}, ok).ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("other origin should not be allowed")
	}
}

// TestEnsureDEMMissingTile checks that a tile absent from S3 is not an error
// and is remembered with a marker file.
func TestEnsureDEMMissingTile(t *testing.T) {
	calls := 0
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.NotFound(w, r)
	}))
	defer s3.Close()

	s := &Splat{
		demDir:     t.TempDir(),
		bucketName: "bucket",
		httpClient: &http.Client{Transport: rewriteTransport{s3.URL}},
		downloads:  map[string]*download{},
		missing:    map[string]bool{},
	}
	tile := "Copernicus_DSM_COG_30_N44_00_W010_00_DEM.tif"
	for range 2 {
		if err := s.ensureDEM(context.Background(), tile, false); err != nil {
			t.Fatalf("missing tile should not fail: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("S3 queried %d times, want 1", calls)
	}
	if _, err := os.Stat(filepath.Join(s.demDir, tile+".missing")); err != nil {
		t.Fatalf("marker not written: %v", err)
	}
}

// TestEnsureDEMDownloadIsAtomic checks that a failed download leaves no tile.
func TestEnsureDEMDownloadIsAtomic(t *testing.T) {
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("partial"))
	}))
	defer s3.Close()

	s := &Splat{
		demDir:     t.TempDir(),
		bucketName: "bucket",
		httpClient: &http.Client{Transport: rewriteTransport{s3.URL}},
		downloads:  map[string]*download{},
		missing:    map[string]bool{},
	}
	tile := "Copernicus_DSM_COG_30_N45_00_E006_00_DEM.tif"
	if err := s.ensureDEM(context.Background(), tile, false); err == nil {
		t.Fatal("truncated download should fail")
	}
	entries, _ := os.ReadDir(s.demDir)
	if len(entries) != 0 {
		t.Fatalf("leftover files after failed download: %v", entries)
	}
}

// rewriteTransport sends every request to a test server.
type rewriteTransport struct{ target string }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme = "http"
	r2.URL.Host = strings.TrimPrefix(rt.target, "http://")
	return http.DefaultTransport.RoundTrip(r2)
}
