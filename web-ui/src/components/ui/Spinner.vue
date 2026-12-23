<script setup lang="ts">
// The one spinner. Size it with a class. Without a `label` it is decoration,
// for use next to words that already say what is happening.
import { Loader2 } from "lucide-vue-next";

defineProps<{ label?: string }>();
</script>

<template>
  <Loader2
    class="size-4 animate-spin"
    :role="label ? 'status' : undefined"
    :aria-label="label"
    :aria-hidden="label ? undefined : 'true'"
  />
</template>
