<template>
    <form novalidate>
        <div class="row g-2">
            <div class="col-6">
                <label for="color_scale" class="form-label">Color Scale</label>
                <select v-model="display.color_scale" id="color_scale" class="form-select form-select-sm" required>
                    <option v-for="c in COLORMAPS" :key="c.value" :value="c.value">{{ c.label }}</option>
                </select>
                <div class="invalid-feedback">Please select a color scale.</div>
            </div>
            <div class="col-6">
                <label for="overlay_transparency" class="form-label">Transparency (%)</label>
                <input v-model="display.overlay_transparency" type="number" class="form-control form-control-sm" id="overlay_transparency" required min="0" max="100" step="1" />
                <div class="invalid-feedback">Transparency must be between 0 and 100 (default: 50).</div>
            </div>
        </div>
    <div class="mt-3 text-center">
      <div>
        <img
          v-if="hasColorbarPreview"
          :src="assetUrl(`colormaps/${display.color_scale}.png`)"
          alt="Colorbar"
          width="256"
          height="30"
          style="border: 1px solid #ccc; display: block; margin: 0 auto;"
        />
        <small v-else class="text-secondary">No local preview image for this colormap.</small>
      </div>
      <div class="d-flex justify-content-between mt-1">
        <span class="badge bg-primary">{{ receiver.rx_sensitivity }} dBm</span>
        <span class="badge bg-secondary">0 dBm</span>
      </div>
      <small class="text-secondary">The scale goes from the receiver sensitivity to 0 dBm.</small>
    </div>
    </form>
</template>

<script setup lang="ts">
import { computed } from "vue";
import { useStore } from "../store.ts";
import { COLORMAPS } from "../types.ts";
const store = useStore();
const display = store.splatParams.display;
const receiver = store.splatParams.receiver;
const hasColorbarPreview = computed(() => COLORMAPS.some((c) => c.value === display.color_scale));
const assetUrl = (path: string) => new URL(path.replace(/^\/+/, ''), document.baseURI).toString();
</script>
