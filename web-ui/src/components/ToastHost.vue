<script setup lang="ts">
// ToastHost renders the app-wide ephemeral toast stack (WEB_UI.md's toast
// model). Mounted once in AppShell; reads the singleton list from toasts.ts and
// renders it bottom-right. Toasts carry a variant
// (error / success) that sets its tone (the Notice look on a white ground); the region stays assertive so
// screen readers announce failures promptly.
import { RouterLink } from "vue-router";
import { X } from "lucide-vue-next";
import Notice from "@/components/ui/Notice.vue";
import { useToasts, dismissToast } from "../toasts";

const { toasts } = useToasts();
</script>

<template>
  <!-- The empty region ignores the pointer, so it never blocks what is behind
       it; each toast takes it back. -->
  <div class="pointer-events-none fixed right-4 bottom-4 z-[100] flex w-max max-w-[min(92vw,22rem)] flex-col gap-2" role="alert" aria-live="assertive">
    <div v-for="t in toasts" :key="t.id" class="pointer-events-auto rounded-xl bg-card shadow-pop">
      <Notice :tone="t.variant" class="items-start py-2 pr-2">
        <div class="flex items-start gap-2">
          <p class="min-w-0 flex-1 py-1">
            {{ t.message }}
            <RouterLink v-if="t.link" :to="t.link.to" class="ml-1 underline underline-offset-2" @click="dismissToast(t.id)">{{ t.link.label }}</RouterLink>
          </p>
          <button
            type="button"
            class="grid size-8 shrink-0 cursor-pointer place-items-center rounded-full hover:bg-muted focus-visible:outline-2 focus-visible:outline-selection"
            aria-label="Dismiss"
            @click="dismissToast(t.id)"
          >
            <X class="size-4" aria-hidden="true" />
          </button>
        </div>
      </Notice>
    </div>
  </div>
</template>
