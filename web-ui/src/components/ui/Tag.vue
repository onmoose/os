<script setup lang="ts">
// A small quiet label. The status tones must come with words that say the same.
import { computed, type HTMLAttributes } from "vue";
import { cn } from "@/lib/utils";

const props = withDefaults(
  defineProps<{ tone?: "neutral" | "success" | "destructive"; class?: HTMLAttributes["class"] }>(),
  { tone: "neutral" },
);

const tones: Record<NonNullable<typeof props.tone>, string> = {
  neutral: "bg-tag text-muted-foreground",
  success: "bg-success/10 text-success",
  destructive: "bg-destructive/10 text-destructive",
};

const classes = computed(() =>
  cn("inline-block rounded-full px-2 py-1 text-[0.8125rem]/4 font-medium", tones[props.tone], props.class),
);
</script>

<template>
  <span :class="classes"><slot /></span>
</template>
