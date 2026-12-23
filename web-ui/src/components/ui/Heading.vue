<script setup lang="ts">
// Shared heading. `level` sets the semantic tag (h1/h2/h3) and the default look
// (docs/specs/DESIGN.md # Type); `as` keeps the look and sets another tag. Level 1 is the "moose" wordmark, the only use of
// font-display here. Another h1, or an h2 that titles a section, passes `class`.
import { computed, type HTMLAttributes } from "vue";
import { cn } from "@/lib/utils";

const props = withDefaults(
  // as sets the tag when the page's outline needs another one.
  defineProps<{ level?: 1 | 2 | 3; as?: "h1" | "h2" | "h3"; class?: HTMLAttributes["class"] }>(),
  { level: 2 },
);

const styles: Record<NonNullable<typeof props.level>, string> = {
  // The auth-screen wordmark.
  1: "font-display text-[2.75rem] leading-none font-bold tracking-tight",
  // Page title.
  2: "text-[2rem]/10 font-medium",
  // Section title.
  3: "text-lg/[1.4375rem] font-bold",
};

const classes = computed(() => cn("text-foreground", styles[props.level], props.class));
</script>

<template>
  <component :is="props.as ?? `h${props.level}`" :class="classes">
    <slot />
  </component>
</template>
