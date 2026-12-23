<script setup lang="ts">
// The top of an app's menu on Home: its icon and name (DASHBOARD.md # Quick menu).
import type { Instance } from "../api";
import AppIcon from "./ui/AppIcon.vue";

defineProps<{ instance: Instance }>();
</script>

<template>
  <div class="mb-1 flex items-center gap-2.5 border-b border-border px-3 pt-1.5 pb-2.5">
    <AppIcon :url="instance.icon_url" :glyph="instance.icon_glyph" class="size-8" />
    <span class="max-w-48 truncate font-bold">{{ instance.name }}</span>
  </div>
</template>
