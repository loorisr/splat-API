package main

import (
	"log"
	"sync"
	"time"
)

// Task status values.
const (
	StatusProcessing = "processing"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
)

// Task is the state of one prediction job.
type Task struct {
	Status   string
	Progress int
	Error    string
	Result   []byte
	Updated  time.Time
}

// TaskStore is a thread-safe in-memory task store.
//
// A task expires ttl after its last update, so a long-running task stays alive
// as long as it reports progress. A background goroutine sweeps expired tasks.
type TaskStore struct {
	mu    sync.Mutex
	ttl   time.Duration
	tasks map[string]*Task
}

// NewTaskStore creates a TaskStore and starts the background cleanup goroutine.
func NewTaskStore(ttl time.Duration) *TaskStore {
	ts := &TaskStore{ttl: ttl, tasks: make(map[string]*Task)}
	go ts.cleanupLoop()
	return ts
}

// Create registers a new task in the processing state.
func (ts *TaskStore) Create(id string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.tasks[id] = &Task{Status: StatusProcessing, Updated: time.Now()}
}

// Update applies fn to the task and refreshes its TTL. It does nothing if the
// task is gone.
func (ts *TaskStore) Update(id string, fn func(*Task)) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tasks[id]
	if !ok {
		return
	}
	fn(t)
	t.Updated = time.Now()
}

// Get returns a copy of the task (without its result), and false if it is
// absent or expired.
func (ts *TaskStore) Get(id string) (Task, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tasks[id]
	if !ok || ts.expired(t, time.Now()) {
		delete(ts.tasks, id)
		return Task{}, false
	}
	c := *t
	c.Result = nil
	return c, true
}

// PopResult returns the result of a completed task and removes the task
// (single consumption).
func (ts *TaskStore) PopResult(id string) ([]byte, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tasks[id]
	if !ok || t.Status != StatusCompleted || t.Result == nil {
		return nil, false
	}
	delete(ts.tasks, id)
	return t.Result, true
}

// CountProcessing returns the number of tasks not yet finished.
func (ts *TaskStore) CountProcessing() int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	n := 0
	for _, t := range ts.tasks {
		if t.Status == StatusProcessing {
			n++
		}
	}
	return n
}

func (ts *TaskStore) expired(t *Task, now time.Time) bool {
	return now.Sub(t.Updated) > ts.ttl
}

// cleanupLoop runs every minute, purging expired tasks.
func (ts *TaskStore) cleanupLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		ts.mu.Lock()
		expired := 0
		for k, t := range ts.tasks {
			if ts.expired(t, now) {
				delete(ts.tasks, k)
				expired++
			}
		}
		ts.mu.Unlock()
		if expired > 0 {
			log.Printf("Task store cleanup: removed %d expired tasks", expired)
		}
	}
}
