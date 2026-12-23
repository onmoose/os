<script setup lang="ts">
// A labelled form field: label, the control, a hint and an error. The Input,
// Select and Textarea inside it take its id, aria-describedby and aria-invalid
// by themselves. Any other control gets the same from the default slot's props.
// Use the `label` and `hint` slots when a plain string is not enough.
import { onBeforeUpdate, provide, reactive, useId, useSlots } from "vue";
import { fieldKey, type FieldState } from "./field";

const props = defineProps<{
  label?: string;
  hint?: string;
  error?: string;
  // id is the control's id. Without one, Field makes one.
  id?: string;
  // compact makes the control 36px high, for dense rows.
  compact?: boolean;
}>();

const slots = useSlots();
const auto = useId();
const state = reactive<FieldState>({ invalid: false, compact: false });

// Slots are not reactive, so the state is read again before each render.
function sync() {
  const id = props.id ?? auto;
  const described = [props.hint || slots.hint ? `${id}-hint` : "", props.error ? `${id}-error` : ""]
    .filter(Boolean)
    .join(" ");
  state.id = id;
  state.describedBy = described || undefined;
  state.invalid = !!props.error;
  state.compact = !!props.compact;
}
sync();
onBeforeUpdate(sync);
provide(fieldKey, state);
</script>

<template>
  <div class="space-y-1.5">
    <label v-if="label || $slots.label" :for="state.id" class="block text-sm font-medium text-foreground">
      <slot name="label">{{ label }}</slot>
    </label>
    <slot :id="state.id" :described-by="state.describedBy" :invalid="state.invalid" />
    <div v-if="hint || $slots.hint" :id="`${state.id}-hint`" class="text-[0.8125rem] text-muted-foreground">
      <slot name="hint">{{ hint }}</slot>
    </div>
    <p v-if="error" :id="`${state.id}-error`" class="text-[0.8125rem] text-destructive">{{ error }}</p>
  </div>
</template>
