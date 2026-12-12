package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Splat wraps the signalserver binary for RF coverage prediction.
//
// Terrain data is automatically downloaded and cached from AWS Open Data:
// https://registry.opendata.aws/copernicus-dem/
//
// Concurrency is limited via a channel semaphore, and DEM tile downloads are
// deduplicated per tile so concurrent requests never download the same tile twice.
type Splat struct {
	binaryPath               string
	demDir                   string
	demCacheDir              string // signalserver -demcache directory, empty = disabled
	antennaDir               string
	bucketName               string
	bucketNameHighResolution string
	maxConcurrentJobs        int
	jobTimeout               time.Duration
	maxRadius                float64       // metres
	semaphore                chan struct{} // limits concurrent signalserver processes
	httpClient               *http.Client

	downloadsMu sync.Mutex
	downloads   map[string]*download // in-flight tile downloads, removed when done
	missingMu   sync.RWMutex
	missing     map[string]bool // tiles known to be absent from S3 (sea)
}

// download is one in-flight tile download shared by every caller asking for it.
type download struct {
	done chan struct{}
	err  error
}

// NewSplat creates a Splat service, verifying the signalserver binary exists
// and creating the DEM directories if needed.
func NewSplat(cfg Config) *Splat {
	if err := os.MkdirAll(cfg.DEMDir, 0755); err != nil {
		log.Fatalf("Failed to create DEM directory %s: %v", cfg.DEMDir, err)
	}
	if cfg.DEMCacheDir != "" {
		if err := os.MkdirAll(cfg.DEMCacheDir, 0755); err != nil {
			log.Fatalf("Failed to create decoded DEM cache directory %s: %v", cfg.DEMCacheDir, err)
		}
	}

	s := &Splat{
		binaryPath:               cfg.SplatBinaryPath,
		demDir:                   cfg.DEMDir,
		demCacheDir:              cfg.DEMCacheDir,
		antennaDir:               cfg.AntennaDir,
		bucketName:               "copernicus-dem-90m", // standard 3-arcsecond / 90 m tiles
		bucketNameHighResolution: "copernicus-dem-30m", // optional 1-arcsecond / 30 m tiles
		maxConcurrentJobs:        cfg.MaxConcurrentJobs,
		jobTimeout:               cfg.JobTimeout,
		maxRadius:                cfg.MaxRadiusKm * 1000,
		semaphore:                make(chan struct{}, cfg.MaxConcurrentJobs),
		httpClient:               &http.Client{Timeout: 2 * time.Minute},
		downloads:                make(map[string]*download),
		missing:                  make(map[string]bool),
	}

	binaryFile := filepath.Join(s.binaryPath, "signalserver")
	if _, err := os.Stat(binaryFile); os.IsNotExist(err) {
		log.Fatalf("signalserver binary not found at %s", binaryFile)
	}

	log.Printf("Initialized SPLAT! — dem_dir: %s, dem_cache_dir: %q, max concurrent jobs: %d, timeout: %s, max radius: %.0f km",
		s.demDir, s.demCacheDir, s.maxConcurrentJobs, s.jobTimeout, s.maxRadius/1000)
	return s
}

// AntennaExists reports whether the <name>.az pattern file is present.
func (s *Splat) AntennaExists(name string) bool {
	_, err := os.Stat(filepath.Join(s.antennaDir, name+".az"))
	return err == nil
}

// erpWatts converts the link budget to the ERP expected by signalserver -erp.
//
// signalserver takes an ERP in watts referenced to a dipole (dBd) that already
// includes the RX antenna gain, and adds 2.14 dB when it converts to dBm
// (models/los.cc). Gains are entered in dBi, hence the -2.14 dB.
func erpWatts(txPowerDbm, txGainDbi, rxGainDbi, systemLossDb float64) float64 {
	erpDbm := txPowerDbm + txGainDbi + rxGainDbi - systemLossDb - 2.14
	return math.Pow(10, (erpDbm-30)/10)
}

// CoveragePrediction executes a SPLAT! coverage prediction and returns the
// resulting GeoTIFF as raw bytes.
//
// Progress is reported via progressCallback (0-100). The method ensures
// required DEM tiles are present, builds the CLI command, runs signalserver
// under the concurrency semaphore, reads the output GeoTIFF, and cleans up.
// Cancelling ctx stops the job (and kills signalserver).
func (s *Splat) CoveragePrediction(ctx context.Context, req *CoveragePredictionRequest, progressCallback func(int)) ([]byte, error) {
	report := func(pct int) {
		if progressCallback != nil {
			progressCallback(pct)
		}
	}

	// Unique job ID used as the output filename prefix.
	jobID := newUUID()
	outputBase := filepath.Join(os.TempDir(), jobID)
	imgPath := outputBase + ".tif"
	defer os.Remove(imgPath)

	radius := math.Min(req.Radius, s.maxRadius)
	if radius != req.Radius {
		log.Printf("Capping radius from %.0f m to %.0f m", req.Radius, s.maxRadius)
	}

	// Phase 1 — download required DEM tiles (0-40 % progress).
	requiredTiles := calculateRequiredTerrainTiles(req.Lat, req.Lon, radius, req.HighResolution)
	n := len(requiredTiles)
	for i, tile := range requiredTiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.ensureDEM(ctx, tile, req.HighResolution); err != nil {
			return nil, fmt.Errorf("failed to get DEM tile %s: %w", tile, err)
		}
		report(int(40 * float64(i+1) / float64(n)))
	}

	climateCode := ClimateMap[req.RadioClimate]
	if climateCode == 0 {
		return nil, fmt.Errorf("unknown radio climate: %s", req.RadioClimate)
	}

	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

	// Phase 2 — build and execute the signalserver command (45-90 % progress).
	binary := filepath.Join(s.binaryPath, "signalserver")
	command := []string{
		binary,
		"-lat", f(req.Lat),
		"-lon", f(req.Lon),
		"-txh", f(req.TxHeight),
		"-cl", strconv.Itoa(climateCode),
		"-terdic", f(req.GroundDielectric),
		"-tercon", f(req.GroundConductivity),
		"-f", f(req.FrequencyMHz),
		"-rel", f(req.TimeFraction),
		"-conf", f(req.SituationFraction),
		"-erp", f(erpWatts(req.TxPower, req.TxGain, req.RxGain, req.SystemLoss)),
		"-color", req.Colormap,
		"-rxh", f(req.RxHeight),
		"-R", f(radius / 1000.0), // signalserver expects km
		"-gc", f(req.ClutterHeight),
		"-o", outputBase,
		"-geotiff",
		"-dbm",
		"-rt", f(req.SignalThreshold),
		"-dem", s.demDir,
		"-pm", strconv.Itoa(req.PropagationModel),
	}

	// Optional antenna pattern and rotation (name validated by the handler).
	if req.AntennaPattern != "" {
		command = append(command, "-ant", filepath.Join(s.antennaDir, req.AntennaPattern))
		if req.AntennaRotation != 0.0 {
			command = append(command, "-rot", f(req.AntennaRotation))
		}
	}

	if s.demCacheDir != "" {
		command = append(command, "-demcache", s.demCacheDir)
	}
	if req.HighResolution {
		command = append(command, "-hd")
	}
	if req.FastDeltaHEveryNPoints > 0 {
		command = append(command, "-fast", strconv.Itoa(req.FastDeltaHEveryNPoints))
	}
	if req.DeltaHPoints > 0 {
		command = append(command, "-dh", strconv.Itoa(req.DeltaHPoints))
	}
	if req.Polarization == "horizontal" {
		command = append(command, "-hp") // default is vertical
	}

	report(45)

	// Acquire the concurrency semaphore (waits while other jobs run).
	select {
	case s.semaphore <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-s.semaphore }()

	log.Printf("Running splat: %v", command)
	runCtx, cancel := context.WithTimeout(ctx, s.jobTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, command[0], command[1:]...)
	t0 := time.Now()
	stdout, err := cmd.Output()
	log.Printf("splat finished in %.1fs", time.Since(t0).Seconds())

	report(90)

	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("splat timed out after %s", s.jobTimeout)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("splat failed (rc=%d)\nstdout: %s\nstderr: %s",
				exitErr.ExitCode(), string(stdout), string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("splat failed: %w\nstdout: %s", err, string(stdout))
	}

	geotiff, err := os.ReadFile(imgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no GeoTIFF output found at '%s'", imgPath)
		}
		return nil, fmt.Errorf("failed to read GeoTIFF: %w", err)
	}

	report(100)
	log.Println("Coverage prediction completed.")
	return geotiff, nil
}

// ensureDEM makes sure the DEM tile is cached in demDir, downloading it from
// the Copernicus AWS S3 bucket if needed.
//
// A tile missing from S3 is normal over the sea: signalserver then assumes
// flat terrain at sea level. The absence is remembered (in memory and with a
// <tile>.missing marker file) so S3 is not asked again.
//
// Concurrent calls for the same tile share one download.
func (s *Splat) ensureDEM(ctx context.Context, tileName string, highResolution bool) error {
	tilePath := filepath.Join(s.demDir, tileName)

	if s.knownMissing(tileName) {
		return nil
	}
	if _, err := os.Stat(tilePath); err == nil {
		log.Printf("DEM hit: %s", tileName)
		return nil
	}

	s.downloadsMu.Lock()
	d, inFlight := s.downloads[tileName]
	if !inFlight {
		d = &download{done: make(chan struct{})}
		s.downloads[tileName] = d
	}
	s.downloadsMu.Unlock()

	if inFlight {
		select {
		case <-d.done:
			return d.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Download detached from ctx: other callers may be waiting on it.
	d.err = s.downloadTile(tileName, highResolution)
	s.downloadsMu.Lock()
	delete(s.downloads, tileName)
	s.downloadsMu.Unlock()
	close(d.done)
	return d.err
}

func (s *Splat) knownMissing(tileName string) bool {
	s.missingMu.RLock()
	known := s.missing[tileName]
	s.missingMu.RUnlock()
	if known {
		return true
	}
	if _, err := os.Stat(filepath.Join(s.demDir, tileName+".missing")); err == nil {
		s.markMissing(tileName, false)
		return true
	}
	return false
}

func (s *Splat) markMissing(tileName string, writeMarker bool) {
	s.missingMu.Lock()
	s.missing[tileName] = true
	s.missingMu.Unlock()
	if writeMarker {
		if err := os.WriteFile(filepath.Join(s.demDir, tileName+".missing"), nil, 0644); err != nil {
			log.Printf("Cannot write missing-tile marker for %s: %v", tileName, err)
		}
	}
}

// downloadTile fetches one tile into demDir. The file is written under a
// temporary name and renamed once complete, so a failed download never leaves
// a truncated tile behind.
func (s *Splat) downloadTile(tileName string, highResolution bool) error {
	tilePath := filepath.Join(s.demDir, tileName)

	// Copernicus DEM tiles are stored as s3://<bucket>/<tile_name_without_.tif>/<tile_name>
	tileDir := strings.TrimSuffix(tileName, ".tif")
	bucket := s.bucketName
	if highResolution {
		bucket = s.bucketNameHighResolution
	}
	url := fmt.Sprintf("https://%s.s3.amazonaws.com/%s/%s", bucket, tileDir, tileName)

	log.Printf("Downloading %s", url)
	resp, err := s.httpClient.Get(url)
	if err != nil {
		return fmt.Errorf("failed to download %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		log.Printf("DEM tile %s not in S3 (sea): assuming sea level", tileName)
		s.markMissing(tileName, true)
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d for %s", resp.StatusCode, url)
	}

	tmp, err := os.CreateTemp(s.demDir, tileName+".*.part")
	if err != nil {
		return fmt.Errorf("failed to create temporary file in %s: %w", s.demDir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op once renamed

	if _, err := io.Copy(tmp, resp.Body); err != nil {
		tmp.Close()
		return fmt.Errorf("failed to write %s: %w", tilePath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to write %s: %w", tilePath, err)
	}
	if err := os.Rename(tmpPath, tilePath); err != nil {
		return fmt.Errorf("failed to store %s: %w", tilePath, err)
	}

	log.Printf("Stored %s in %s", tileName, s.demDir)
	return nil
}

// copernicusFilename generates the standard Copernicus DEM filename for a tile.
//
// Examples:
//
//	Copernicus_DSM_COG_30_N45_00_E006_00_DEM.tif   (90 m, lat 45, lon 6)
//	Copernicus_DSM_COG_10_S33_00_W070_00_DEM.tif   (30 m, lat -33, lon -70)
func copernicusFilename(lat, lon float64, highResolution bool) string {
	res := "30"
	if highResolution {
		res = "10"
	}
	latVal := int(math.Floor(lat))
	lonVal := int(math.Floor(lon))
	ns := "N"
	if latVal < 0 {
		ns = "S"
	}
	ew := "E"
	if lonVal < 0 {
		ew = "W"
	}
	return fmt.Sprintf("Copernicus_DSM_COG_%s_%s%02d_00_%s%03d_00_DEM.tif", res, ns, absInt(latVal), ew, absInt(lonVal))
}

// calculateRequiredTerrainTiles returns the list of Copernicus DEM filenames
// needed to cover the bounding box defined by lat/lon/radius.
//
// Uses a great-circle approximation to compute the bounding box in degrees.
// Longitudes wrap around the antimeridian, latitudes are clamped to the
// dataset (±90), and near the poles the box covers every longitude.
func calculateRequiredTerrainTiles(lat, lon, radius float64, highResolution bool) []string {
	earthRadius := 6378137.0
	deltaDeg := (radius / earthRadius) * (180.0 / math.Pi)
	latMin := max(int(math.Floor(lat-deltaDeg)), -90)
	latMax := min(int(math.Floor(lat+deltaDeg)), 89)

	var lonMin, lonMax int
	cosLat := math.Cos(lat * math.Pi / 180.0)
	if lonDelta := deltaDeg / math.Max(cosLat, 1e-9); lat+deltaDeg >= 90 || lat-deltaDeg <= -90 || lonDelta >= 180 {
		lonMin, lonMax = -180, 179
	} else {
		lonMin = int(math.Floor(lon - lonDelta))
		lonMax = int(math.Floor(lon + lonDelta))
	}

	var tiles []string
	for latTile := latMin; latTile <= latMax; latTile++ {
		for lonTile := lonMin; lonTile <= lonMax; lonTile++ {
			wrapped := ((lonTile+180)%360+360)%360 - 180
			tiles = append(tiles, copernicusFilename(float64(latTile), float64(wrapped), highResolution))
		}
	}
	log.Printf("Required tiles: %v", tiles)
	return tiles
}

// absInt returns the absolute value of x as an int.
func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
