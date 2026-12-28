<script setup lang="ts">
// A 48px pill for picking a view, such as a Store category. `selected` fills it
// black. Put the icon in the `icon` slot.
import { computed, type Component, type HTMLAttributes } from "vue";
import { cn } from "@/lib/utils";

const props = withDefaults(
  defineProps<{ selected?: boolean; as?: string | Component; class?: HTMLAttributes["class"] }>(),
  { selected: false, as: "button" },
);

const classes = computed(() =>
  cn(
    "inline-flex h-12 shrink-0 cursor-pointer items-center gap-2.5 rounded-full px-5 text-base font-bold whitespace-nowrap transition duration-200 ease-spring active:scale-[0.96] motion-reduce:transition-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection",
    props.selected ? "bg-accent text-accent-foreground" : "bg-card text-card-foreground hover:bg-panel",
    props.class,
  ),
);
</script>

<template>
  <component
    :is="as"
    :type="as === 'button' ? 'button' : undefined"
    :aria-pressed="as === 'button' ? selected : undefined"
    :class="classes"
  >
    <span v-if="$slots.icon" class="-ml-2 grid size-6 place-items-center" aria-hidden="true"><slot name="icon" /></span>
    <slot />
  </component>
</template>
