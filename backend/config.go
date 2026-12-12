package main

import (
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds the runtime settings, read from environment variables.
type Config struct {
	Port              string
	SplatBinaryPath   string
	DEMDir            string
	DEMCacheDir       string // signalserver -demcache directory, empty = disabled
	AntennaDir        string
	MaxConcurrentJobs int           // signalserver processes running at the same time
	MaxQueuedTasks    int           // tasks accepted but not finished; beyond this /predict returns 429
	JobTimeout        time.Duration // limit for one signalserver run
	TaskTTL           time.Duration // how long a task is kept after its last update
	MaxRadiusKm       float64       // radius cap (signalserver supports up to 100 km)
	CORSOrigins       []string      // allowed origins; empty disables CORS
}

// LoadConfig reads the configuration from the environment, with defaults
// matching the Docker image.
func LoadConfig() Config {
	return Config{
		Port:              envOrDefault("PORT", "8080"),
		SplatBinaryPath:   envOrDefault("SPLAT_BINARY_PATH", "/app"),
		DEMDir:            envOrDefault("DEM_DIR", "/app/DEM"),
		DEMCacheDir:       os.Getenv("DEM_DECODED_CACHE_DIR"),
		AntennaDir:        envOrDefault("ANTENNA_DIR", "/app/antenna"),
		MaxConcurrentJobs: envInt("MAX_CONCURRENT_JOBS", 1),
		MaxQueuedTasks:    envInt("MAX_QUEUED_TASKS", 10),
		JobTimeout:        envDuration("JOB_TIMEOUT", 10*time.Minute),
		TaskTTL:           envDuration("TASK_TTL", 10*time.Minute),
		MaxRadiusKm:       envFloat("MAX_RADIUS_KM", 100),
		CORSOrigins:       envList("CORS_ORIGINS"),
	}
}

// envOrDefault returns the value of the environment variable key, or defaultVal if unset.
func envOrDefault(key, defaultVal string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultVal
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		log.Fatalf("%s must be a positive integer, got %q", key, v)
	}
	return n
}

func envFloat(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		log.Fatalf("%s must be a positive number, got %q", key, v)
	}
	return f
}

// envDuration accepts a Go duration ("90s", "10m") or a bare number of seconds.
func envDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		log.Fatalf("%s must be a duration (e.g. 300s, 10m), got %q", key, v)
	}
	return d
}

func envList(key string) []string {
	var out []string
	for _, s := range strings.Split(os.Getenv(key), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
