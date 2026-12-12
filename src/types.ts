// Colormaps accepted by the API (GET /colormaps); a preview image exists in
// public/colormaps/<name>.png for each one (see utils/generate_colorbars.py).
export const COLORMAPS: { value: string; label: string }[] = [
    { value: 'heat', label: 'Heat' },
    { value: 'jet', label: 'Jet' },
    { value: 'turbo', label: 'Turbo' },
    { value: 'viridis', label: 'Viridis' },
    { value: 'magma', label: 'Magma' },
    { value: 'plasma', label: 'Plasma' },
    { value: 'inferno', label: 'Inferno' },
    { value: 'hot', label: 'Hot' },
    { value: 'parula', label: 'Parula' },
    { value: 'gray', label: 'Gray' },
    { value: 'hsv', label: 'HSV' },
    { value: 'cubehelix', label: 'Cubehelix' },
    { value: 'cividis', label: 'Cividis' },
    { value: 'github', label: 'GitHub' },
];

export type SimulationState = 'idle' | 'running' | 'completed' | 'failed';

export interface Site {
    params: SplatParams;
    taskId: string;
    raster: any;          // parsed georaster (markRaw)
    geotiff: Blob;        // raw GeoTIFF returned by the API, for download
    visible: boolean;
    rasterLayer?: any;    // GeoRasterLayer (markRaw)
}
export interface SplatParams {
    transmitter: {
        name: string;
        tx_lat: number;
        tx_lon: number;
        tx_power: number;
        tx_freq: number;
        tx_height: number;
        tx_gain: number;
    };
    receiver: {
        rx_sensitivity: number;
        rx_height: number;
        rx_gain: number;
        rx_loss: number;
    };
    environment: {
        radio_climate: string;
        polarization: string;
        clutter_height: number;
        ground_dielectric: number;
        ground_conductivity: number;
    };
    simulation: {
        situation_fraction: number;
        time_fraction: number;
        simulation_extent: number;
        high_resolution: boolean;
        fast_delta_h_every_n_points: number;
        delta_h_points: number;
    };
    display: {
        color_scale: string;
        overlay_transparency: number;
    };
}
