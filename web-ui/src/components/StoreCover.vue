<script setup lang="ts">
// StoreCover: an app card's cover. With a `url` it shows that picture. The
// catalog sends no covers yet, so without one (or when it fails to load) it is
// drawn from the app's icon: a big blurred copy as the ground and the sharp
// icon in the middle. The fixed ratio means nothing moves when pictures arrive,
// and `contain` keeps the blur cheap with many cards on screen.
import { ref, watch } from "vue";
import type { CatalogEntry } from "../api";
import AppIcon from "@/components/ui/AppIcon.vue";
import { coverColor } from "../lib/storeLayout";

const props = defineProps<{ app: CatalogEntry; url?: string | null }>();

const brokenCover = ref(false);
const brokenIcon = ref(false);
watch(() => props.url, () => (brokenCover.value = false));
watch(() => props.app.icon_url, () => (brokenIcon.value = false));
</script>

<template>
  <span class="relative block aspect-[300/168] w-full overflow-hidden rounded-xl [contain:strict]" aria-hidden="true">
    <img
      v-if="url && !brokenCover"
      :src="url"
      alt=""
      class="size-full object-cover"
      loading="lazy"
      decoding="async"
      @error="brokenCover = true"
    />
    <span v-else class="absolute inset-0 grid place-items-center" :style="{ background: coverColor(app.id) }">
      <img
        v-if="app.icon_url && !brokenIcon"
        :src="app.icon_url"
        alt=""
        class="absolute top-1/2 left-1/2 aspect-square w-[87%] max-w-none -translate-x-1/2 -translate-y-1/2 object-contain opacity-75 blur-[34px] saturate-150"
        loading="lazy"
        decoding="async"
        @error="brokenIcon = true"
      />
      <AppIcon
        :url="app.icon_url"
        :glyph="app.icon_glyph"
        class="relative aspect-square h-auto w-1/4 shadow-[0_14px_34px_-8px_#0008]"
      />
    </span>
  </span>
</template>
