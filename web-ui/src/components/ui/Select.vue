<script setup lang="ts">
// A native <select> with our own chevron. Put <option>s in the slot. `class`
// sizes the wrapper (a width, a flex share); everything else falls through to
// the <select>.
import { computed, useAttrs } from "vue";
import { ChevronDown } from "lucide-vue-next";
import { cn } from "@/lib/utils";
import { controlClass, sizeClass, useField } from "./field";

defineOptions({ inheritAttrs: false });
const props = defineProps<{ compact?: boolean }>();
const model = defineModel<string | number>();

const field = useField();
const attrs = useAttrs();
const rest = computed(() => {
  const { class: _class, ...others } = attrs;
  return others;
});
const classes = computed(() =>
  cn(controlClass, sizeClass(props.compact || !!field?.compact), "cursor-pointer appearance-none truncate pr-9"),
);
</script>

<template>
  <span :class="cn('relative block', attrs.class as string)">
    <select
      v-model="model"
      :id="field?.id"
      :aria-describedby="field?.describedBy"
      :aria-invalid="field?.invalid || undefined"
      v-bind="rest"
      :class="classes"
    >
      <slot />
    </select>
    <ChevronDown
      class="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted-foreground"
      aria-hidden="true"
    />
  </span>
</template>
