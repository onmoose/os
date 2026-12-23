<script setup lang="ts">
// The category chips under the banner: "All", then the catalog's own
// categories in its order. On a phone the row scrolls sideways. From the sm
// width up it wraps, so every chip is in reach of a plain mouse.
import { LayoutGrid } from "lucide-vue-next";
import type { CatalogCategoryRef } from "../api";
import Chip from "@/components/ui/Chip.vue";
import { categoryLook } from "../lib/storeLayout";

defineProps<{
  categories: CatalogCategoryRef[];
  // selected is a category id, "" for All, or null while a search shows.
  selected: string | null;
}>();
defineEmits<{ select: [id: string] }>();
</script>

<template>
  <nav aria-label="Categories" class="overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
    <div class="mx-auto flex w-max gap-2 p-1 sm:w-full sm:flex-wrap sm:justify-center">
      <Chip :selected="selected === ''" @click="$emit('select', '')">
        <template #icon><LayoutGrid class="size-5" /></template>
        All
      </Chip>
      <Chip v-for="c in categories" :key="c.id" :selected="selected === c.id" @click="$emit('select', c.id)">
        <template #icon>
          <component :is="categoryLook(c.id).icon" class="size-5" :style="{ color: categoryLook(c.id).color }" />
        </template>
        {{ c.label }}
      </Chip>
    </div>
  </nav>
</template>
