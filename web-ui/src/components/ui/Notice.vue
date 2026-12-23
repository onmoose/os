<script setup lang="ts">
// A tinted box that says something about the page: a title, a body in the slot,
// or both. Pass `role` ("status" or "alert") when a screen reader should read
// it out as it appears.
import { computed, type HTMLAttributes } from "vue";
import { CircleCheck, Info, TriangleAlert } from "lucide-vue-next";
import { cn } from "@/lib/utils";

const props = withDefaults(
  defineProps<{
    tone?: "info" | "warning" | "error" | "success";
    title?: string;
    class?: HTMLAttributes["class"];
  }>(),
  { tone: "info" },
);

const tones = {
  info: { box: "bg-info/10 text-info", icon: Info },
  warning: { box: "bg-warning/10 text-warning", icon: TriangleAlert },
  error: { box: "bg-destructive/10 text-destructive", icon: TriangleAlert },
  success: { box: "bg-success/10 text-success", icon: CircleCheck },
};

const classes = computed(() => cn("flex gap-3 rounded-xl px-4 py-3 text-sm", tones[props.tone].box, props.class));
</script>

<template>
  <div :class="classes">
    <component :is="tones[tone].icon" class="mt-0.5 size-4 shrink-0" aria-hidden="true" />
    <div class="min-w-0 flex-1 space-y-1">
      <p v-if="title" class="font-bold">{{ title }}</p>
      <slot />
    </div>
  </div>
</template>
