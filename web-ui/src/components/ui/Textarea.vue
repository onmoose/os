<script setup lang="ts">
// The one multi-line box. Native attributes fall through to the <textarea>.
import { computed, useAttrs } from "vue";
import { cn } from "@/lib/utils";
import { controlClass, useField } from "./field";

defineOptions({ inheritAttrs: false });
const model = defineModel<string>();

const field = useField();
const attrs = useAttrs();
const classes = computed(() => cn(controlClass, "px-3.5 py-2.5 text-base sm:text-[0.9375rem]", attrs.class as string));
</script>

<template>
  <textarea
    v-model="model"
    :id="field?.id"
    :aria-describedby="field?.describedBy"
    :aria-invalid="field?.invalid || undefined"
    v-bind="$attrs"
    :class="classes"
  />
</template>
