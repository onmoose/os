<script setup lang="ts">
// A white card. No line and no shadow at rest (DESIGN.md # Shape, depth,
// motion). The caller sets the padding.
import { computed, type Component, type HTMLAttributes } from "vue";
import { cn } from "@/lib/utils";

const props = withDefaults(defineProps<{ as?: string | Component; class?: HTMLAttributes["class"] }>(), { as: "div" });
const classes = computed(() => cn("rounded-xl bg-card text-card-foreground", props.class));
</script>

<template>
  <component :is="as" :class="classes"><slot /></component>
</template>
