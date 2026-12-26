<script setup lang="ts">
// A closed box that opens on its title: the native <details>. `open` sets how
// it starts.
import { ChevronDown } from "lucide-vue-next";

defineProps<{ title: string; open?: boolean }>();
</script>

<template>
  <details class="group rounded-xl bg-card ring-1 ring-border ring-inset" :open="open">
    <summary
      class="flex cursor-pointer list-none items-center justify-between gap-3 rounded-xl px-4 py-3 text-sm font-medium focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-selection [&::-webkit-details-marker]:hidden"
    >
      {{ title }}
      <ChevronDown class="size-4 shrink-0 text-muted-foreground transition-transform group-open:rotate-180" aria-hidden="true" />
    </summary>
    <div class="px-4 pb-4">
      <slot />
    </div>
  </details>
</template>
