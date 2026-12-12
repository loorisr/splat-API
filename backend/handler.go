package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
)

// maxRequestBytes bounds the /predict request body.
const maxRequestBytes = 64 << 10

// Predictor runs a coverage prediction. *Splat implements it; tests use a fake.
type Predictor interface {
	CoveragePrediction(ctx context.Context, req *CoveragePredictionRequest, progress func(int)) ([]byte, error)
	AntennaExists(name string) bool
}

// Handler groups the HTTP handlers for the SPLAT! API endpoints.
type Handler struct {
	store *TaskStore
	splat Predictor
	ctx   context.Context // cancelled on shutdown: running tasks are failed
	queue chan struct{}   // one slot per accepted, unfinished task
}

// NewHandler creates a Handler. ctx is the server lifetime; maxQueued bounds
// the number of tasks accepted but not yet finished.
func NewHandler(ctx context.Context, store *TaskStore, splat Predictor, maxQueued int) *Handler {
	return &Handler{store: store, splat: splat, ctx: ctx, queue: make(chan struct{}, maxQueued)}
}

// Predict handles POST /predict.
// It validates the request, creates a task in the store, and launches
// the SPLAT! coverage prediction asynchronously. Returns a task_id immediately.
func (h *Handler) Predict(w http.ResponseWriter, r *http.Request) {
	var req CoveragePredictionRequest
	body := http.MaxBytesReader(w, r.Body, maxRequestBytes)
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON: " + err.Error()})
		return
	}

	if err := req.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.AntennaPattern != "" && !h.splat.AntennaExists(req.AntennaPattern) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "antenna_pattern: unknown pattern " + req.AntennaPattern})
		return
	}

	select {
	case h.queue <- struct{}{}:
	default:
		w.Header().Set("Retry-After", "30")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many tasks in progress, retry later"})
		return
	}

	taskID := newUUID()
	h.store.Create(taskID)

	go h.runSplat(taskID, &req)

	writeJSON(w, http.StatusOK, map[string]string{"task_id": taskID})
}

// GetStatus handles GET /status/{task_id}.
// Returns the current status ("processing", "completed", or "failed"), the
// progress percentage (0-100), and the error message for failed tasks.
func (h *Handler) GetStatus(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("task_id")
	task, ok := h.store.Get(taskID)
	if !ok {
		log.Printf("Task %s not found", taskID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Task not found"})
		return
	}

	resp := map[string]any{
		"task_id":  taskID,
		"status":   task.Status,
		"progress": task.Progress,
	}
	switch task.Status {
	case StatusCompleted:
		resp["progress"] = 100
	case StatusFailed:
		resp["error"] = task.Error
	}

	writeJSON(w, http.StatusOK, resp)
}

// GetResult handles GET /result/{task_id}.
// For completed tasks it returns the GeoTIFF bytes (image/tiff) and removes
// the task from the store (single consumption). For failed tasks it returns
// the error details. For still-processing tasks it returns status "processing".
func (h *Handler) GetResult(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("task_id")
	task, ok := h.store.Get(taskID)
	if !ok {
		log.Printf("Task %s not found", taskID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Task not found"})
		return
	}

	switch task.Status {
	case StatusCompleted:
		data, ok := h.store.PopResult(taskID)
		if !ok {
			// Consumed by a concurrent request between Get and PopResult.
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Task not found"})
			return
		}
		w.Header().Set("Content-Type", "image/tiff")
		w.Header().Set("Content-Disposition", "attachment; filename="+taskID+".tif")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		w.Write(data)
	case StatusFailed:
		writeJSON(w, http.StatusOK, map[string]any{"status": StatusFailed, "error": task.Error})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": StatusProcessing})
	}
}

// Health handles GET /health, returning a simple liveness check.
func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Colormaps handles GET /colormaps, listing the colormaps accepted by /predict.
func (h *Handler) Colormaps(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, AvailableColormaps)
}

// runSplat executes the coverage prediction in a background goroutine and
// records progress, the GeoTIFF result, or the error in the store.
func (h *Handler) runSplat(taskID string, req *CoveragePredictionRequest) {
	defer func() { <-h.queue }()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Panic in SPLAT! task %s: %v", taskID, r)
			h.fail(taskID, "internal error")
		}
	}()

	log.Printf("Starting SPLAT! coverage prediction for task %s", taskID)

	geotiff, err := h.splat.CoveragePrediction(h.ctx, req, func(pct int) {
		h.store.Update(taskID, func(t *Task) { t.Progress = pct })
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			err = errors.New("server shutting down")
		}
		log.Printf("Error in SPLAT! task %s: %v", taskID, err)
		h.fail(taskID, err.Error())
		return
	}

	h.store.Update(taskID, func(t *Task) {
		t.Status = StatusCompleted
		t.Progress = 100
		t.Result = geotiff
	})
	log.Printf("Task %s marked as completed", taskID)
}

func (h *Handler) fail(taskID, msg string) {
	h.store.Update(taskID, func(t *Task) {
		t.Status = StatusFailed
		t.Error = msg
	})
}

// writeJSON serializes data as JSON and writes it with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
