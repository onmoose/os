<script setup lang="ts">
import { ChevronDown } from "lucide-vue-next";
import Menu from "@/components/ui/Menu.vue";
import Spinner from "@/components/ui/Spinner.vue";

defineProps<{
  label: string;
  disabled?: boolean;
  // loading shows a spinner before the label (e.g. a running install, #150).
  loading?: boolean;
  // When items is empty the chevron is hidden and this renders as a plain button.
  items?: { label: string; action: () => void }[];
}>();

const emit = defineEmits<{ click: [] }>();

const half =
  "relative inline-flex h-[2.375rem] cursor-pointer items-center bg-accent text-[0.9375rem] font-medium text-accent-foreground transition-colors hover:bg-accent-hover focus-visible:z-10 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection disabled:cursor-not-allowed disabled:opacity-50";
</script>

<template>
  <div class="inline-flex">
    <button
      type="button"
      :disabled="disabled"
      :class="[half, 'px-4', items?.length ? 'rounded-l-full' : 'rounded-full']"
      @click="emit('click')"
    >
      <Spinner v-if="loading" class="mr-1.5" />
      {{ label }}
    </button>

    <Menu v-if="items?.length" :items="items" :disabled="disabled">
      <template #trigger>
        <button
          type="button"
          :disabled="disabled"
          :class="[half, 'rounded-r-full border-l border-accent-foreground/20 pr-3 pl-2']"
          aria-label="More install options"
        >
          <ChevronDown class="size-4" aria-hidden="true" />
        </button>
      </template>
    </Menu>
  </div>
</template>
