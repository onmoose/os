<script setup lang="ts">
// Shared pill button: the one source of truth for the dashboard's buttons
// (docs/specs/DESIGN.md # Shared parts). Native button attrs (type, disabled,
// @click, …) fall through to the root element.
import { computed, type Component, type HTMLAttributes } from "vue";
import { cn } from "@/lib/utils";

const props = withDefaults(
  defineProps<{
    variant?: "primary" | "secondary" | "ghost" | "danger";
    size?: "sm" | "md" | "lg" | "icon";
    as?: string | Component;
    class?: HTMLAttributes["class"];
  }>(),
  { variant: "primary", size: "md", as: "button" },
);

const base =
  "inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-full font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection disabled:pointer-events-none disabled:opacity-50";

const variants: Record<NonNullable<typeof props.variant>, string> = {
  primary: "bg-accent text-accent-foreground hover:bg-accent-hover",
  // See-through black, so it reads on beige, on white and on a dialog.
  secondary: "bg-tag text-foreground hover:bg-foreground/15",
  ghost: "text-foreground hover:bg-muted",
  danger: "bg-destructive text-accent-foreground hover:bg-destructive/90",
};

const sizes: Record<NonNullable<typeof props.size>, string> = {
  sm: "h-[1.875rem] px-3.5 text-[0.8125rem]",
  md: "h-[2.375rem] px-4 text-[0.9375rem]",
  lg: "h-[2.6875rem] px-6 text-base",
  icon: "size-9 text-sm",
};

const classes = computed(() => cn(base, variants[props.variant], sizes[props.size], props.class));
</script>

<template>
  <component :is="as" :class="classes">
    <slot />
  </component>
</template>
