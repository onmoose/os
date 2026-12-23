<script setup lang="ts">
// Shared "are you sure?" pop-up on Dialog: a title, a short body in the default
// slot, and Cancel / confirm buttons. The caller opens it through a template
// ref:
//
//   <ConfirmDialog ref="confirm" title="Delete it?" confirm-label="Delete" danger @confirm="remove">
//     <p>This cannot be undone.</p>
//   </ConfirmDialog>
//   confirm.value?.open()
//
// The confirm button closes the dialog before it emits `confirm`, so the
// handler runs with the dialog already gone. Cancel and Esc just close it and
// emit nothing. A click outside does nothing.
import { ref } from "vue";
import Button from "@/components/ui/Button.vue";
import Dialog from "@/components/ui/Dialog.vue";

withDefaults(defineProps<{ title: string; confirmLabel?: string; cancelLabel?: string; danger?: boolean }>(), {
  confirmLabel: "Confirm",
  cancelLabel: "Cancel",
});
const emit = defineEmits<{ confirm: [] }>();

const dialog = ref<InstanceType<typeof Dialog> | null>(null);

function open() {
  dialog.value?.open();
}

function close() {
  dialog.value?.close();
}

function confirm() {
  close();
  emit("confirm");
}

defineExpose({ open, close });
</script>

<template>
  <Dialog ref="dialog" :title="title" @dismiss="close">
    <div class="space-y-2 text-[0.9375rem] text-muted-foreground">
      <slot />
    </div>
    <template #footer>
      <Button type="button" variant="secondary" @click="close">{{ cancelLabel }}</Button>
      <Button type="button" :variant="danger ? 'danger' : 'primary'" @click="confirm">{{ confirmLabel }}</Button>
    </template>
  </Dialog>
</template>
