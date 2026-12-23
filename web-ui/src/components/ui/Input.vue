<script setup lang="ts">
// The one text box. Native attributes and events fall through to the <input>.
// v-model works, with .number and .trim. Not for checkboxes, radios or files.
import { computed, ref, useAttrs } from "vue";
import { cn } from "@/lib/utils";
import { controlClass, sizeClass, useField } from "./field";

defineOptions({ inheritAttrs: false });
const props = defineProps<{ compact?: boolean }>();
const model = defineModel<string | number>();

const field = useField();
const attrs = useAttrs();
const classes = computed(() => cn(controlClass, sizeClass(props.compact || !!field?.compact), attrs.class as string));

const el = ref<HTMLInputElement | null>(null);
defineExpose({ focus: () => el.value?.focus(), click: () => el.value?.click() });
</script>

<template>
  <input
    ref="el"
    v-model="model"
    :id="field?.id"
    :aria-describedby="field?.describedBy"
    :aria-invalid="field?.invalid || undefined"
    v-bind="$attrs"
    :class="classes"
  />
</template>
