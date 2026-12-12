// Signal Coverage Prediction API (Go implementation)
//
// Provides endpoints to predict radio signal coverage
// using the ITM (Irregular Terrain Model) via SPLAT! (https://github.com/jmcmellen/splat).
//
// Endpoints:
//   - /predict:  Accepts a signal coverage prediction request and starts a background task.
//   - /status/{task_id}: Retrieves the status of a given prediction task.
//   - /result/{task_id}: Retrieves the result (GeoTIFF file) of a given prediction task.
//   - /colormaps: Lists the accepted colormaps.
//   - /health: Liveness check.

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

func main() {
	cfg := LoadConfig()

	// Cancelled on SIGINT/SIGTERM: running tasks are failed, then the server stops.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store := NewTaskStore(cfg.TaskTTL)
	splatService := NewSplat(cfg)
	handler := NewHandler(ctx, store, splatService, cfg.MaxQueuedTasks)

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           corsMiddleware(cfg.CORSOrigins, newMux(handler, filepath.Join("app", "ui"))),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		log.Printf("Starting Go SPLAT! API server on :%s", cfg.Port)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down…")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("Shutdown error: %v", err)
	}
}

// newMux wires the API routes and, when uiDir exists, the frontend.
func newMux(handler *Handler, uiDir string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /predict", handler.Predict)
	mux.HandleFunc("GET /status/{task_id}", handler.GetStatus)
	mux.HandleFunc("GET /result/{task_id}", handler.GetResult)
	mux.HandleFunc("GET /colormaps", handler.Colormaps)
	mux.HandleFunc("GET /health", handler.Health)

	// Frontend: if the Vue app was built to app/ui/, serve it as a SPA.
	// Otherwise return a JSON message so the API is still usable without the UI.
	if _, err := os.Stat(uiDir); err == nil {
		log.Printf("Serving frontend from %s", uiDir)
		mux.Handle("GET /", spaFileServer(uiDir))
	} else {
		log.Printf("Frontend build not found at %s", uiDir)
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{
				"message": "API is running. Build the Vue app to app/ui to serve it from the Go backend.",
			})
		})
	}
	return mux
}

// corsMiddleware adds CORS headers for the configured origins. With no
// origins configured CORS is disabled (the UI is served from the same origin).
// "*" allows any origin, without credentials.
func corsMiddleware(origins []string, next http.Handler) http.Handler {
	if len(origins) == 0 {
		return next
	}
	allowAll := slices.Contains(origins, "*")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (allowAll || slices.Contains(origins, origin)) {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// spaFileServer serves static files from root and falls back to index.html for
// unknown paths (standard SPA behavior). Directories are never listed.
func spaFileServer(root string) http.Handler {
	fs := http.FileServer(http.Dir(root))
	index := filepath.Join(root, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.ServeFile(w, r, index)
			return
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(filepath.Clean("/"+r.URL.Path))))
		switch {
		case err != nil:
			http.ServeFile(w, r, index)
		case info.IsDir():
			http.NotFound(w, r)
		default:
			if strings.HasPrefix(r.URL.Path, "/assets/") {
				// Vite file names are content-hashed.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			fs.ServeHTTP(w, r)
		}
	})
}

// newUUID returns a random RFC 4122 version 4 UUID.
func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	buf := make([]byte, 36)
	hex.Encode(buf[:8], b[:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], b[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], b[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], b[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:], b[10:])
	return string(buf)
}
