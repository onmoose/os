<script setup lang="ts">
// The category chips under the banner: "All", then the catalog's own
// categories in its order. On a phone the row scrolls sideways. From the sm
// width up it wraps, so every chip is in reach of a plain mouse.
import { computed } from "vue";
import allIcon from "@/assets/category-icons/all.svg";
import type { CatalogCategoryRef } from "../api";
import Chip from "@/components/ui/Chip.vue";
import { categoryLook } from "../lib/storeLayout";

const props = defineProps<{
  categories: CatalogCategoryRef[];
  // selected is a category id, "" for All, or null while a search shows.
  selected: string | null;
}>();
defineEmits<{ select: [id: string] }>();

const chips = computed(() => props.categories.map((c) => ({ ...c, look: categoryLook(c.id) })));
</script>

<template>
  <nav aria-label="Categories" class="overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
    <div class="mx-auto flex w-max gap-2 p-1 sm:w-full sm:flex-wrap sm:justify-center">
      <Chip :selected="selected === ''" @click="$emit('select', '')">
        <!-- The file is drawn for the black chip, so it is inverted on a white one. -->
        <template #icon><img :src="allIcon" alt="" :class="selected === '' ? '' : 'invert'" /></template>
        All
      </Chip>
      <Chip v-for="c in chips" :key="c.id" :selected="selected === c.id" @click="$emit('select', c.id)">
        <template #icon>
          <img v-if="c.look.src !== undefined" :src="c.look.src" alt="" />
          <component :is="c.look.icon" v-else class="size-5" :style="{ color: c.look.color }" />
        </template>
        {{ c.label }}
      </Chip>
    </div>
  </nav>
</template>
