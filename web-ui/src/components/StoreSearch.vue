<script setup lang="ts">
// The Store's search field. It is drawn in the middle of the top bar
// (#topbar-center) for as long as the Store is open. The suggestions show as
// small chips under the field while it has focus and is empty. Cmd+K or Ctrl+K
// focuses it.
import { computed, onMounted, onUnmounted, ref } from "vue";
import { X } from "lucide-vue-next";
import DesignIcon from "@/components/ui/DesignIcon.vue";

const query = defineModel<string>({ required: true });
defineProps<{ suggestions: string[] }>();
// search asks to search for this text at once, with no debounce.
const emit = defineEmits<{ search: [text: string] }>();

const input = ref<HTMLInputElement | null>(null);
const focused = ref(false);
const dismissed = ref(false);
const open = computed(() => focused.value && !dismissed.value && query.value === "");
const shortcut = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ K" : "Ctrl K";

function onFocusIn() {
  if (!focused.value) dismissed.value = false;
  focused.value = true;
}
function onFocusOut(e: FocusEvent) {
  const box = e.currentTarget as HTMLElement;
  if (!box.contains(e.relatedTarget as Node | null)) focused.value = false;
}
function onEscape() {
  if (open.value) dismissed.value = true;
  else if (query.value) query.value = "";
  else input.value?.blur();
}
function pick(s: string) {
  emit("search", s);
  input.value?.focus();
}
function clear() {
  query.value = "";
  input.value?.focus();
}

function onKey(e: KeyboardEvent) {
  if (!(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey || e.key.toLowerCase() !== "k") return;
  // Not while a dialog is over the page.
  if (document.querySelector('dialog[open], [aria-modal="true"]')) return;
  e.preventDefault();
  dismissed.value = false;
  input.value?.focus();
  input.value?.select();
}
onMounted(() => window.addEventListener("keydown", onKey));
onUnmounted(() => window.removeEventListener("keydown", onKey));
</script>

<template>
  <Teleport defer to="#topbar-center">
    <div
      class="pointer-events-auto relative w-full max-w-[30rem] min-w-0"
      @focusin="onFocusIn"
      @focusout="onFocusOut"
      @keydown.esc.prevent="onEscape"
    >
      <form
        role="search"
        class="flex h-12 items-center gap-2 rounded-full bg-glass pr-1 pl-3 sm:pr-2 sm:pl-4 backdrop-blur-xl focus-within:bg-glass-strong focus-within:outline-2 focus-within:outline-selection"
        @submit.prevent="emit('search', query)"
      >
        <DesignIcon name="search" class="size-[0.9375rem] shrink-0 text-foreground/50" />
        <input
          ref="input"
          v-model="query"
          type="search"
          placeholder="Search apps"
          aria-label="Search apps"
          autocomplete="off"
          class="h-full min-w-0 flex-1 bg-transparent text-base text-foreground outline-none placeholder:text-muted-foreground [&::-webkit-search-cancel-button]:hidden"
          @input="dismissed = false"
        />
        <button
          v-if="query"
          type="button"
          aria-label="Clear search"
          class="grid size-8 shrink-0 cursor-pointer place-items-center rounded-full text-muted-foreground hover:bg-muted hover:text-foreground focus-visible:outline-2 focus-visible:outline-selection"
          @click="clear"
        >
          <X class="size-4" aria-hidden="true" />
        </button>
        <kbd v-else class="hidden shrink-0 pr-2 font-sans text-sm text-muted-foreground sm:block" aria-hidden="true">
          {{ shortcut }}
        </kbd>
      </form>
      <div
        v-if="open && suggestions.length"
        role="group"
        aria-label="Suggested searches"
        class="absolute top-full right-0 left-0 z-20 mt-2 flex flex-wrap gap-2 rounded-3xl bg-glass-strong p-3 shadow-pop backdrop-blur-xl motion-safe:animate-menu"
      >
        <button
          v-for="s in suggestions"
          :key="s"
          type="button"
          class="max-w-full cursor-pointer truncate rounded-full bg-card px-3 py-1.5 text-sm font-medium text-foreground hover:bg-panel focus-visible:outline-2 focus-visible:outline-selection"
          @mousedown.prevent
          @click="pick(s)"
        >
          {{ s }}
        </button>
      </div>
    </div>
  </Teleport>
</template>
