<script setup lang="ts">
// StorePackCard: one pack on the store landing and in search results: its art,
// with the title and a line of app names over a dark fade. The whole card opens
// the pack page (/store/packs/:id). A pack never installs in one step: the pack
// page lists its apps, each with its own Install button.
import { computed } from "vue";
import { RouterLink } from "vue-router";
import type { CatalogPack } from "../api";
import StoreArt from "./StoreArt.vue";

const props = defineProps<{ pack: CatalogPack }>();

const apps = computed(() => props.pack.apps ?? []);
const names = computed(() => {
  const all = apps.value.map((a) => a.name);
  return all.length > 3 ? `${all.slice(0, 3).join(", ")} and ${all.length - 3} more` : all.join(", ");
});
</script>

<template>
  <RouterLink
    :to="`/store/packs/${encodeURIComponent(pack.id)}`"
    class="group relative isolate block h-80 overflow-hidden rounded-4xl text-accent-foreground focus-visible:outline-2 focus-visible:-outline-offset-4 focus-visible:outline-selection sm:h-[25rem]"
    :aria-label="`View pack: ${pack.title}. ${names}`"
  >
    <StoreArt :id="pack.id" :url="pack.illustration_url" :apps="apps" />
    <!-- The fade stops under the drawn icons. It is still 60% dark at 40% of the
         height, above the words, so white text keeps 4.5:1 on white art. -->
    <span class="absolute inset-0 bg-linear-to-t from-foreground/80 via-foreground/60 via-40% to-transparent to-56%" />
    <span class="absolute inset-x-6 bottom-6 block sm:inset-x-10 sm:bottom-9">
      <span class="line-clamp-2 text-[1.75rem]/[2.1875rem] font-bold break-words">{{ pack.title }}</span>
      <span class="mt-2.5 block truncate text-sm/[1.125rem] font-medium">{{ names }}</span>
    </span>
  </RouterLink>
</template>
