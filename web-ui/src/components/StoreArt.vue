<script setup lang="ts">
// StoreArt: the art of a pack: its illustration, or, when it has none or the
// image fails to load, a ground drawn from its apps' icons. It fills its
// parent, which sets the size and the corners. The illustration URL is the
// brain's own route (GET /api/v1/catalog/illustration), so the art stays
// same-origin like an app icon.
import { computed, ref, watch } from "vue";
import type { CatalogEntry } from "../api";
import AppIcon from "@/components/ui/AppIcon.vue";
import { coverColor } from "../lib/storeLayout";

const props = defineProps<{
  id: string;
  url?: string | null;
  apps: CatalogEntry[];
  // centered puts the drawn icons in the middle. Without it they sit higher,
  // to leave the bottom for the pack card's words.
  centered?: boolean;
}>();

const broken = ref(false);
watch(() => props.url, () => (broken.value = false));
const shown = computed(() => props.apps.slice(0, 3));
</script>

<template>
  <span class="absolute inset-0 block overflow-hidden" aria-hidden="true" :style="{ background: coverColor(id) }">
    <img
      v-if="url && !broken"
      :src="url"
      alt=""
      class="size-full object-cover"
      loading="lazy"
      decoding="async"
      @error="broken = true"
    />
    <template v-else>
      <img
        v-if="shown[0]?.icon_url"
        :src="shown[0].icon_url"
        alt=""
        class="absolute -top-1/4 left-1/2 w-full max-w-none -translate-x-1/2 opacity-60 blur-[60px] saturate-150"
        loading="lazy"
        decoding="async"
      />
      <span class="absolute inset-x-0 top-0 flex items-center justify-center gap-4" :class="centered ? 'h-full' : 'h-[64%]'">
        <AppIcon
          v-for="a in shown"
          :key="a.id"
          :url="a.icon_url"
          :glyph="a.icon_glyph"
          class="size-16 shadow-[0_14px_34px_-8px_#0008] sm:size-24"
        />
      </span>
    </template>
  </span>
</template>
