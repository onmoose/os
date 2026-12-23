<script setup lang="ts">
// The one pop-up window: a native <dialog> opened with showModal(), so the page
// behind it is blocked, focus moves into it, and the browser puts it on top.
//
// Open it with the `open` prop, or with open() and close() through a template
// ref. It never closes by itself: it emits `dismiss` with what the person did
// (Esc, the X, or a click outside), and the caller decides what that means.
//
// Nothing that is portalled to <body> (a Menu, a reka-ui listbox) can show
// above it, because of the browser's top layer.
import { onMounted, ref, useId, watch, type HTMLAttributes } from "vue";
import { X } from "lucide-vue-next";
import { cn } from "@/lib/utils";

const props = defineProps<{
  title?: string;
  open?: boolean;
  // closable shows the X.
  closable?: boolean;
  dismissOnBackdrop?: boolean;
  class?: HTMLAttributes["class"];
}>();
const emit = defineEmits<{ dismiss: [reason: "esc" | "close" | "backdrop"] }>();

const dialog = ref<HTMLDialogElement | null>(null);
const titleId = useId();
let closedByUs = false;

function open() {
  if (dialog.value && !dialog.value.open) dialog.value.showModal();
}
function close() {
  if (!dialog.value?.open) return;
  closedByUs = true;
  dialog.value.close();
}
defineExpose({ open, close });

onMounted(() => {
  if (props.open) open();
});
watch(
  () => props.open,
  (now) => (now ? open() : close()),
  { flush: "post" },
);

// Esc is stopped at the key press, so the browser does not close the dialog on
// its own. `cancel` covers the other ways to ask (a phone's Back gesture).
function onEsc() {
  emit("dismiss", "esc");
}
// A browser may still close a dialog that refused once. Treat that as Esc, and
// put it back if the caller still wants it open.
function onClose() {
  if (closedByUs) {
    closedByUs = false;
    return;
  }
  if (props.open) open();
  emit("dismiss", "esc");
}
function onClick(e: MouseEvent) {
  if (props.dismissOnBackdrop && e.target === dialog.value) emit("dismiss", "backdrop");
}
</script>

<template>
  <dialog
    ref="dialog"
    :aria-labelledby="titleId"
    :class="
      cn(
        'm-auto w-[calc(100%-2rem)] max-w-md rounded-4xl bg-panel p-0 text-left text-foreground shadow-dialog backdrop:bg-foreground/30 motion-safe:open:animate-dialog',
        props.class,
      )
    "
    @keydown.esc.prevent="onEsc"
    @cancel.prevent="onEsc"
    @close="onClose"
    @click="onClick"
  >
    <div class="space-y-4 p-6">
      <div v-if="title || $slots.header || closable" class="flex items-start gap-4">
        <div :id="titleId" class="min-w-0 flex-1">
          <slot name="header">
            <h2 class="text-[1.375rem]/7 font-bold">{{ title }}</h2>
          </slot>
        </div>
        <button
          v-if="closable"
          type="button"
          class="-mt-1 -mr-1 grid size-8 shrink-0 cursor-pointer place-items-center rounded-full text-muted-foreground hover:bg-muted hover:text-foreground"
          aria-label="Close"
          @click="emit('dismiss', 'close')"
        >
          <X class="size-4" aria-hidden="true" />
        </button>
      </div>
      <slot />
      <div v-if="$slots.footer" class="flex flex-wrap justify-end gap-2">
        <slot name="footer" />
      </div>
    </div>
  </dialog>
</template>
