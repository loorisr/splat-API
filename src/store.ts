import { defineStore } from 'pinia';
import { markRaw, watch } from 'vue';
import { randanimalSync } from 'randanimal';
import L from 'leaflet';
import GeoRasterLayer from 'georaster-layer-for-leaflet';
import parseGeoraster from 'georaster';
import 'leaflet-easyprint';
import { COLORMAPS, type Site, type SimulationState, type SplatParams } from './types.ts';
import { cloneObject } from './utils.ts';
import { redPinMarker } from './layers.ts';

const API_COLORMAPS = new Set(COLORMAPS.map((c) => c.value));
const RASTER_LAYER_RESOLUTION = 128;
const POLL_INTERVAL_MS = 1000;
const MAX_POLL_DURATION_MS = 30 * 60 * 1000;
const PARAMS_STORAGE_KEY = 'splatParams';
const appUrl = (path: string) => new URL(path.replace(/^\/+/, ''), document.baseURI).toString();
const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

function defaultParams(): SplatParams {
  return {
    transmitter: {
      name: randanimalSync(),
      tx_lat: 45.5,
      tx_lon: 6.0,
      tx_power: 0.1,
      tx_freq: 145.5,
      tx_height: 2.0,
      tx_gain: 2.0
    },
    receiver: {
      rx_sensitivity: -130.0,
      rx_height: 1.0,
      rx_gain: 2.0,
      rx_loss: 2.0
    },
    environment: {
      radio_climate: 'continental_temperate',
      polarization: 'vertical',
      clutter_height: 1.0,
      ground_dielectric: 15.0,
      ground_conductivity: 0.005
    },
    simulation: {
      situation_fraction: 95.0,
      time_fraction: 95.0,
      simulation_extent: 30.0,
      high_resolution: false,
      fast_delta_h_every_n_points: 50,
      delta_h_points: 0
    },
    display: {
      color_scale: 'plasma',
      overlay_transparency: 50
    },
  };
}

// Defaults overridden by the parameters saved in localStorage, section by
// section, ignoring keys that no longer exist.
function loadParams(): SplatParams {
  const params = defaultParams();
  try {
    const saved = JSON.parse(localStorage.getItem(PARAMS_STORAGE_KEY) ?? '{}');
    for (const section of Object.keys(params) as (keyof SplatParams)[]) {
      const target = params[section] as Record<string, unknown>;
      for (const [key, value] of Object.entries(saved?.[section] ?? {})) {
        if (key in target && typeof value === typeof target[key]) {
          target[key] = value;
        }
      }
    }
  } catch {
    // Corrupt storage: keep the defaults.
  }
  return params;
}

// Turns an API error body ({"error": "..."}) into a readable message.
async function responseError(response: Response, prefix: string): Promise<Error> {
  let detail = `HTTP ${response.status}`;
  try {
    const body = await response.json();
    if (body?.error) detail = body.error;
  } catch {
    // Not JSON: keep the status.
  }
  return new Error(`${prefix}: ${detail}`);
}

const useStore = defineStore('store', {
  state() {
    return {
      map: undefined as undefined | L.Map,
      currentMarker: undefined as undefined | L.Marker,
      localSites: [] as Site[],
      simulationState: 'idle' as SimulationState,
      progress: 0,
      errorMessage: '',
      splatParams: loadParams(),
    }
  },
  actions: {
    setTxCoords(lat: number, lon: number) {
      this.splatParams.transmitter.tx_lat = lat
      this.splatParams.transmitter.tx_lon = lon
    },
    // Moves the transmitter marker to the coordinates in the form.
    updateMarker() {
      if (!this.map) {
        return;
      }
      // v-model gives '' while a number input is empty.
      const { tx_lat: lat, tx_lon: lon } = this.splatParams.transmitter as { tx_lat: unknown; tx_lon: unknown };
      const valid = typeof lat === 'number' && typeof lon === 'number' &&
        Number.isFinite(lat) && Number.isFinite(lon) && Math.abs(lat) <= 90 && Math.abs(lon) <= 180;
      if (!valid) {
        return;
      }
      if (this.currentMarker) {
        this.currentMarker.setLatLng([lat, lon]);
      } else {
        this.currentMarker = markRaw(
          L.marker([lat, lon], { icon: redPinMarker }).addTo(this.map as L.Map).bindPopup("Transmitter site")
        );
      }
    },
    removeSite(index: number) {
      if (!this.map) {
        return
      }
      const [removedSite] = this.localSites.splice(index, 1)
      if (removedSite?.rasterLayer && this.map.hasLayer(removedSite.rasterLayer)) {
        this.map.removeLayer(removedSite.rasterLayer as L.Layer);
      }
      this.redrawSites()
    },
    toggleSiteVisibility(index: number) {
      const site = this.localSites[index];
      if (!site) {
        return;
      }
      site.visible = !site.visible;
      this.redrawSites();
    },
    downloadSite(index: number) {
      const site = this.localSites[index];
      if (!site) {
        return;
      }
      const url = URL.createObjectURL(site.geotiff);
      const link = document.createElement('a');
      link.href = url;
      link.download = `${site.params.transmitter.name.replace(/[^\w.-]+/g, '_') || site.taskId}.tif`;
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 0);
    },
    redrawSites() {
      if (!this.map) {
        return;
      }

      this.localSites.forEach((site: Site) => {
        const opacity = Math.max(0, Math.min(1, (100 - site.params.display.overlay_transparency) / 100));

        if (!site.rasterLayer) {
          const hasAlphaBand =
            Array.isArray(site.raster?.mins) &&
            site.raster.mins.length >= 4;

          site.rasterLayer = markRaw(new GeoRasterLayer({
            georaster: site.raster,
            opacity,
            resolution: RASTER_LAYER_RESOLUTION,
            // Preserve alpha from RGBA GeoTIFFs returned by the API.
            // This avoids transparent pixels being rendered as gray.
            pixelValuesToColorFn: hasAlphaBand
              ? ((values: number[]) => {
                  if (!values || values.length < 4) {
                    return null;
                  }
                  const [r, g, b, a] = values;
                  if (!Number.isFinite(a) || a <= 0) {
                    return null;
                  }
                  return `rgba(${r}, ${g}, ${b}, ${a / 255})`;
                }) as any
              : undefined,
          }));
        }

        const layer = site.rasterLayer as any;
        if (typeof layer.setOpacity === "function") {
          layer.setOpacity(opacity);
        }

        if (site.visible) {
          if (!this.map!.hasLayer(layer)) {
            layer.addTo(this.map as L.Map);
          }
          if (typeof layer.bringToFront === "function") {
            layer.bringToFront();
          }
        } else if (this.map!.hasLayer(layer)) {
          this.map!.removeLayer(layer);
        }
      });
    },
    initMap() {
      // Leaflet objects are kept out of Vue's reactivity (no Proxy wrapping).
      this.map = markRaw(L.map("map", {
        zoom: 10,
        zoomControl: false,
      }));
      const position: [number, number] = [this.splatParams.transmitter.tx_lat, this.splatParams.transmitter.tx_lon];
      this.map.setView(position, 10);

      L.control.zoom({ position: "bottomleft" }).addTo(this.map as L.Map);

      const cartoLight = L.tileLayer('https://{s}.basemaps.cartocdn.com/light_all/{z}/{x}/{y}{r}.png', {
        attribution: '© OpenStreetMap contributors © CARTO',
      });

      const streetLayer = L.tileLayer('https://{s}.tile.openstreetmap.org/{z}/{x}/{y}.png', {
        attribution: '© OpenStreetMap contributors',
      })

      const satelliteLayer = L.tileLayer('https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}', {
        attribution: 'Tiles © Esri — Source: Esri, USGS, NOAA',
      });

      const topoLayer = L.tileLayer('https://{s}.tile.opentopomap.org/{z}/{x}/{y}.png', {
        attribution: 'Map data: © OpenStreetMap contributors, SRTM | OpenTopoMap',
      });

      streetLayer.addTo(this.map as L.Map);

      const baseLayers = {
        "OSM": streetLayer,
        "Carto Light": cartoLight,
        "Satellite": satelliteLayer,
        "Topo Map": topoLayer
      };

      (L as any).easyPrint({
        title: "Save",
        position: "bottomleft",
        sizeModes: ["A4Portrait", "A4Landscape"],
        filename: "sites",
        exportOnly: true
      }).addTo(this.map as L.Map);

      L.control.layers(baseLayers, {}, {
        position: "bottomleft",
      }).addTo(this.map as L.Map);

      this.map.on("baselayerchange", () => {
        this.redrawSites(); // Re-apply the GeoRasterLayer on top
      });

      this.updateMarker();
      watch(
        () => [this.splatParams.transmitter.tx_lat, this.splatParams.transmitter.tx_lon],
        () => this.updateMarker(),
      );
      watch(
        () => this.splatParams,
        (params) => localStorage.setItem(PARAMS_STORAGE_KEY, JSON.stringify(params)),
        { deep: true },
      );
      this.redrawSites();
    },
    async runSimulation() {
      if (this.simulationState === 'running') {
        return;
      }
      this.simulationState = 'running';
      this.progress = 0;
      this.errorMessage = '';
      try {
        const txPowerWatts = Number(this.splatParams.transmitter.tx_power);
        if (!Number.isFinite(txPowerWatts) || txPowerWatts <= 0) {
          throw new Error("Transmitter power must be greater than 0 W.");
        }

        const selectedColormap = this.splatParams.display.color_scale;
        const colormap = API_COLORMAPS.has(selectedColormap) ? selectedColormap : 'heat';
        const params = cloneObject(this.splatParams) as SplatParams;

        const payload = {
          // Transmitter parameters
          lat: params.transmitter.tx_lat,
          lon: params.transmitter.tx_lon,
          tx_height: params.transmitter.tx_height,
          tx_power: 10 * Math.log10(txPowerWatts) + 30,
          tx_gain: params.transmitter.tx_gain,
          frequency_mhz: params.transmitter.tx_freq,

          // Receiver parameters
          rx_height: params.receiver.rx_height,
          rx_gain: params.receiver.rx_gain,
          signal_threshold: params.receiver.rx_sensitivity,
          system_loss: params.receiver.rx_loss,

          // Environment parameters
          clutter_height: params.environment.clutter_height,
          ground_dielectric: params.environment.ground_dielectric,
          ground_conductivity: params.environment.ground_conductivity,
          radio_climate: params.environment.radio_climate,
          polarization: params.environment.polarization,

          // Simulation parameters
          radius: params.simulation.simulation_extent * 1000,
          situation_fraction: params.simulation.situation_fraction,
          time_fraction: params.simulation.time_fraction,
          high_resolution: params.simulation.high_resolution,
          fast_delta_h_every_n_points: params.simulation.fast_delta_h_every_n_points,
          delta_h_points: params.simulation.delta_h_points,

          // Display parameters
          colormap,
        };

        const predictResponse = await fetch(appUrl("predict"), {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(payload),
        });
        if (!predictResponse.ok) {
          throw await responseError(predictResponse, "Cannot start the simulation");
        }
        const { task_id: taskId } = await predictResponse.json();

        // Poll until the task finishes.
        const deadline = Date.now() + MAX_POLL_DURATION_MS;
        for (;;) {
          if (Date.now() > deadline) {
            throw new Error("The simulation is taking too long, giving up.");
          }
          await sleep(POLL_INTERVAL_MS);
          const statusResponse = await fetch(appUrl(`status/${taskId}`));
          if (!statusResponse.ok) {
            throw await responseError(statusResponse, "Cannot get the simulation status");
          }
          const statusData = await statusResponse.json();
          if (statusData.status === "failed") {
            throw new Error(`Simulation failed: ${statusData.error || 'unknown error'}`);
          }
          this.progress = Number(statusData.progress) || 0;
          if (statusData.status === "completed") {
            break;
          }
        }

        const resultResponse = await fetch(appUrl(`result/${taskId}`));
        if (!resultResponse.ok) {
          throw await responseError(resultResponse, "Cannot fetch the simulation result");
        }
        const arrayBuffer = await resultResponse.arrayBuffer();
        // Copy before parsing: the parser may transfer the buffer to a worker.
        const geotiff = new Blob([arrayBuffer], { type: 'image/tiff' });
        const geoRaster = await parseGeoraster(arrayBuffer);
        this.localSites.push({
          params,
          taskId,
          raster: markRaw(geoRaster),
          geotiff: markRaw(geotiff),
          visible: true,
          rasterLayer: undefined
        });
        this.splatParams.transmitter.name = randanimalSync();
        this.redrawSites();
        this.simulationState = 'completed';
      } catch (error) {
        console.error("Simulation error:", error);
        this.errorMessage = error instanceof Error ? error.message : String(error);
        this.simulationState = 'failed';
      }
    }
  }
});

export { useStore }
