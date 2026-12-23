<script setup lang="ts">
// StoreAppChip: a small icon tile for one app, its name as the tooltip. Used
// on pack cards and as the fallback art of a slide or pack with no
// illustration. The size comes from the parent's class.
import type { CatalogEntry } from "../api";
import AppIcon from "@/components/ui/AppIcon.vue";

defineProps<{ app: CatalogEntry }>();
</script>

<template>
  <AppIcon :url="app.icon_url" :glyph="app.icon_glyph" :name="app.name" :title="app.name" />
</template>
