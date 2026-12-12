# Signal Coverage Prediction API

A Go REST service for predicting radio signal coverage using the Irregular Terrain Model (ITM) via SPLAT! (Signal Propagation, Loss, And Terrain)/Signal Server. This API provides asynchronous computation of coverage maps with GeoTIFF output.

It is based on [Meshtastic Site Planner](https://github.com/meshtastic/meshtastic-site-planner) and the API is 100% compatible but uses a more optimized SPLAT! version (modified Signal-Server) and a backend in Go.

## Features

- **Asynchronous Coverage Prediction**: Submit prediction requests and poll for results
- **GeoTIFF Output**: Returns coverage maps as standard GeoTIFF files
- **Propagation models**: ITM (Longley-Rice) by default, ITWOM v3.0 and 11 other models selectable with `propagation_model`
- **Automatic Terrain Data**: Downloads and caches DEM (Digital Elevation Model) data from AWS Open Data
- **Multiple Colormaps**: Support for various visualization colormaps (heat, jet, turbo, viridis, magma, plasma, inferno, hot, parula, gray, hsv, cubehelix, cividis, github)
- **RESTful API**: Simple HTTP endpoints for integration
- **Docker Support**: Easy deployment with Docker and Docker Compose

## Architecture

The service consists of:
- **Go** HTTP server (standard library only), which also serves the Vue web UI
- **SPLAT!** binary (`signalserver`) for signal propagation calculations
- **In-memory task store** for tracking prediction jobs
- **Background goroutines** for long-running predictions, with a bounded queue
- **Automatic DEM fetching** from Copernicus DEM datasets

## API Endpoints

### `POST /predict`
Start a new coverage prediction task.

**Request Body** (JSON):
```json
{
  "lat": 48.8566,
  "lon": 2.3522,
  "tx_height": 30.0,
  "tx_power": 50.0,
  "tx_gain": 10.0,
  "frequency_mhz": 905.0,
  "rx_height": 1.5,
  "rx_gain": 2.0,
  "signal_threshold": -100.0,
  "clutter_height": 0.0,
  "ground_dielectric": 15.0,
  "ground_conductivity": 0.005,
  "radius": 100000.0,
  "system_loss": 0.0,
  "radio_climate": "continental_temperate",
  "polarization": "vertical",
  "situation_fraction": 50.0,
  "time_fraction": 90.0,
  "colormap": "heat",
  "high_resolution": false,
  "delta_h_points": 0,
  "fast_delta_h_every_n_points": 50,
  "propagation_model": 1,
  "antenna_pattern": null,
  "antenna_rotation": 0.0
}
```

**Response**:
```json
{
  "task_id": "550e8400-e29b-41d4-a716-446655440000"
}
```

Errors: `400` with `{"error": "..."}` for an invalid request, `429` when `MAX_QUEUED_TASKS` tasks are already in progress.

### `GET /status/{task_id}`
Check the status of a prediction task.

**Response**:
```json
{
  "task_id": "550e8400-e29b-41d4-a716-446655440000",
  "status": "processing",
  "progress": 45
}
```

Status values: `processing`, `completed`, `failed`. A failed task also has an `error` field. A task is forgotten `TASK_TTL` after its last update (`404 Task not found`).

### `GET /result/{task_id}`
Download the GeoTIFF result for a completed task.

**Response**: GeoTIFF file (`image/tiff`). The result can be downloaded only once.

### `GET /colormaps`
List of the accepted `colormap` values.

### `GET /health`
Liveness check: `{"status": "ok"}`.

## Request Parameters

### Transmitter Parameters
- `lat` (float): Transmitter latitude in degrees (-90 to 90)
- `lon` (float): Transmitter longitude in degrees (-180 to 180)
- `tx_height` (float): Transmitter height above ground in meters (≥ 1 m)
- `tx_power` (float): Transmitter power in dBm (-60 to 90 dBm)
- `tx_gain` (float): Transmitter antenna gain in dBi (≥ 0, default: 1)
- `frequency_mhz` (float): Operating frequency in MHz (20-30000 MHz)

### Receiver Parameters
- `rx_height` (float): Receiver height above ground in meters (≥ 1 m)
- `rx_gain` (float): Receiver antenna gain in dBi (≥ 0, default: 1)
- `signal_threshold` (float): Signal cutoff in dBm (≤ 0, default: -100). It is also the bottom of the colour scale, which goes up to 0 dBm.

Signal-Server takes an ERP referenced to a dipole (dBd) that includes both antenna gains. The API sends `tx_power + tx_gain + rx_gain - system_loss - 2.14` dBm, so gains are in dBi.

A field omitted from the request gets its default. A field sent as `0` stays `0`.

### Environmental Parameters
- `clutter_height` (float): Ground clutter height in meters (≥ 0)
- `ground_dielectric` (float): Ground dielectric constant (default: 15.0)
- `ground_conductivity` (float): Ground conductivity in S/m (default: 0.005)

### Model Settings
- `radius` (float): Model maximum range in meters (≥ 1 m, capped at `MAX_RADIUS_KM`, 100 km by default)
- `system_loss` (float): System loss in dB (default: 0.0)
- `radio_climate` (string): One of: "equatorial", "continental_subtropical", "maritime_subtropical", "desert", "continental_temperate", "maritime_temperate_land", "maritime_temperate_sea"
- `polarization` (string): "horizontal" or "vertical"
- `situation_fraction` (float): Percentage of locations where prediction is valid (1-100, default: 50)
- `time_fraction` (float): Percentage of times where prediction is valid (1-100, default: 90)
- `delta_h_points` (int): ITM delta-H interpolation points. `0` keeps legacy ITM behavior.
- `fast_delta_h_every_n_points` (int): default `50` (recommended by Signal-Server). `0` disables `-fast`; positive values enable `-fast N` and recompute ITM delta-H every `N` points.
- `propagation_model` (int): Propagation model 1–13 (default: 1 = ITM). 1=ITM, 2=LOS, 3=Hata, 4=ECC33, 5=SUI, 6=COST-Hata, 7=FSPL, 8=ITWOM, 9=Ericsson, 10=Plane earth, 11=Egli VHF/UHF, 12=Soil, 13=NTIA ITM

### Antenna Pattern
- `antenna_pattern` (string, optional): Basename of the antenna pattern files in `ANTENNA_DIR` (without the `.az`/`.el` extension, no path). `<name>.az` must exist, otherwise the request is rejected. If omitted, an isotropic pattern is used.
- `antenna_rotation` (float): Antenna pattern rotation in degrees (0.0–359.0, default: 0.0). Only applied when `antenna_pattern` is set.

### Visualization
- `colormap` (string): Colormap for visualization: "heat" (default), "jet", "turbo", "viridis", "magma", "plasma", "inferno", "hot", "parula", "gray", "hsv", "cubehelix", "cividis", "github"
- `high_resolution` (boolean): Use high resolution (30m) instead of standard (90m). Calculation are 9 times slower (default: False)
- `min_dbm`, `max_dbm` (float): accepted for compatibility with Meshtastic Site Planner, but ignored: the colour scale is always `[signal_threshold, 0 dBm]`.

## Quick Start

### Prerequisites
- Docker and Docker Compose

### Using Docker (Recommended)

Use built docker image: `docker pull ghcr.io/loorisr/splat-api:latest`. It runs on any x86-64 CPU. The `latest-n100` tag is tuned for Intel N100 (and other AVX2 CPUs of the same generation) and crashes on CPUs without AVX2.

Or build from Dockerfile:

1. Clone the repository:
```bash
git clone https://github.com/loorisr/splat-API.git
cd splat-API
```

2. Build and run with Docker Compose:
```bash
docker compose up --build
```

`docker-compose.yml` builds `signalserver` for an Intel N100 (`SIGNALSERVER_ARCH: alderlake`). Remove that build argument on other CPUs.

The API will be available at `http://localhost:8080`

### Development

```bash
cd backend && go test ./... && go run .   # API on :8080 (needs signalserver, see SPLAT_BINARY_PATH)
pnpm install && pnpm dev                  # UI with hot reload, proxied to the API
pnpm build                                # builds the UI into app/ui, served by the Go server
```


## Technical Details

### SPLAT! Integration
The service uses a precompiled `signalserver` binary (SPLAT! variant) to perform ITM calculations. The binary is run as a subprocess with command-line arguments, under a timeout (`JOB_TIMEOUT`).
The source code is available here: [Signal-Server](https://github.com/loorisr/Signal-Server)

### Terrain Data
Digital Elevation Model (DEM) data is automatically downloaded from AWS Open Data Copernicus DEM:
- 90m resolution dataset by default
- 30m high-resolution available
- Tiles are cached locally in the configured DEM directory
- Automatic fetching based on prediction location
- Tiles absent from the dataset (open sea) are skipped, and Signal-Server assumes sea level there. The absence is recorded with a `<tile>.missing` file so S3 is not asked again
- Downloads are written to a temporary file and renamed when complete

### Task Management
- In-memory task store: a task expires `TASK_TTL` after its last update
- Background execution in goroutines, at most `MAX_QUEUED_TASKS` tasks in progress
- At most `MAX_CONCURRENT_JOBS` `signalserver` processes at once
- Progress tracking via callback
- On `SIGTERM`, running jobs are stopped and the server shuts down cleanly

## Configuration

### Environment Variables
| Variable | Default | Description |
|---|---|---|
| `PORT` | `8080` | HTTP port |
| `SPLAT_BINARY_PATH` | `/app` | Directory containing the `signalserver` binary |
| `DEM_DIR` | `/app/DEM` | DEM tile cache (Copernicus GeoTIFF) |
| `DEM_DECODED_CACHE_DIR` | disabled | Signal-Server's decoded DEM tile cache (`-demcache`, raw float32 tiles, ~15 % faster runs, uses more disk space than the GeoTIFF tiles). Set to `/app/DEM_cache` in `docker-compose.yml` |
| `ANTENNA_DIR` | `/app/antenna` | Antenna pattern files (`<name>.az`, `<name>.el`) |
| `MAX_CONCURRENT_JOBS` | `1` | `signalserver` processes running at the same time |
| `MAX_QUEUED_TASKS` | `10` | Tasks in progress (queued or running) before `/predict` answers `429` |
| `JOB_TIMEOUT` | `10m` | Time limit for one `signalserver` run (`600`, `600s` or `10m`) |
| `TASK_TTL` | `10m` | How long a task is kept after its last update |
| `MAX_RADIUS_KM` | `100` | Radius cap (Signal-Server supports up to 100 km) |
| `CORS_ORIGINS` | disabled | Comma-separated allowed origins, or `*`. Not needed when the UI is served by this server |

## Performance Considerations

- **Radius Limitation**: Maximum radius is capped at 100 km (100,000 m)
- **DEM Resolution**: Higher resolution (30m) provides more details but requires more data download and longer computation (x9)
- **Concurrent Jobs**: 1 by default (`MAX_CONCURRENT_JOBS`)
- **Job Timeout**: 10 minutes by default (`JOB_TIMEOUT`); raise it for high resolution with a large radius

## Limitations

- In-memory task store (not persistent across restarts)
- Maximum prediction radius of 100 km

## Acknowledgments

- SPLAT! by John A. Magliacane, KD2BD (https://www.qsl.net/kd2bd/splat.html)
- Irregular Terrain Model (ITM) by the Institute for Telecommunication Sciences
- Copernicus DEM data provided by ESA and AWS Open Data
- Meshtastic team for their [Meshtastic Site Planner](https://github.com/meshtastic/meshtastic-site-planner)
