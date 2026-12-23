<script setup lang="ts">
// A round 48px glass control for the top bar (docs/specs/DESIGN.md # Layout).
// It shows only an icon or a picture, so `label` is required and is what a
// screen reader says. `count` draws the unread badge; 0 or nothing hides it.
import { computed, type Component, type HTMLAttributes } from "vue";
import { cn } from "@/lib/utils";

const props = withDefaults(
  defineProps<{ label: string; count?: number; as?: string | Component; class?: HTMLAttributes["class"] }>(),
  { count: 0, as: "button" },
);

const classes = computed(() =>
  cn(
    "relative inline-grid size-12 shrink-0 cursor-pointer place-items-center rounded-full bg-glass text-foreground backdrop-blur-xl transition duration-200 ease-spring hover:bg-glass-hover active:scale-95 motion-reduce:transition-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection",
    props.class,
  ),
);
</script>

<template>
  <component
    :is="as"
    :type="as === 'button' ? 'button' : undefined"
    :class="classes"
    :aria-label="count > 0 ? `${label} (${count})` : label"
  >
    <slot />
    <span
      v-if="count > 0"
      aria-hidden="true"
      class="absolute -top-0.5 -right-0.5 grid h-5 min-w-5 place-items-center rounded-full bg-badge px-1 text-xs font-bold text-accent-foreground"
    >
      {{ count > 99 ? "99+" : count }}
    </span>
  </component>
</template>
