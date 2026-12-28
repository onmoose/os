<script setup lang="ts">
// The category chips under the banner: "All", then the catalog's own
// categories in its order, on one line that scrolls sideways. A side with more
// chips fades out and has an arrow, for a mouse with no sideways wheel. A touch
// screen swipes, so it has the fade only.
import { computed, nextTick, onMounted, ref, watch } from "vue";
import { ChevronLeft, ChevronRight } from "lucide-vue-next";
import allIcon from "@/assets/category-icons/all.svg";
import type { CatalogCategoryRef } from "../api";
import Chip from "@/components/ui/Chip.vue";
import IconButton from "@/components/ui/IconButton.vue";
import { categoryLook } from "../lib/storeLayout";
import { useSideScroll } from "../useSideScroll";

const props = defineProps<{
  categories: CatalogCategoryRef[];
  // selected is a category id, "" for All, or null while a search shows.
  selected: string | null;
}>();
defineEmits<{ select: [id: string] }>();

const chips = computed(() => props.categories.map((c) => ({ ...c, look: categoryLook(c.id) })));

const row = ref<HTMLElement | null>(null);
const { atStart, atEnd, measure, moveBy } = useSideScroll(row);
function page(direction: -1 | 1) {
  moveBy(direction * (row.value?.clientWidth ?? 0) * 0.7);
}

// A category can be picked elsewhere (Show all, a link), so bring its chip into
// view. Only the row moves, never the page. EDGE clears the arrow and the fade.
const EDGE = 88;
function reveal() {
  const chip = row.value?.querySelector('[aria-pressed="true"]')?.getBoundingClientRect();
  const box = row.value?.getBoundingClientRect();
  if (!chip || !box) return;
  if (chip.left < box.left + EDGE) moveBy(chip.left - box.left - EDGE);
  else if (chip.right > box.right - EDGE) moveBy(chip.right - box.right + EDGE);
}
onMounted(reveal);
watch(() => props.selected, () => nextTick(reveal));
</script>

<template>
  <nav aria-label="Categories" class="relative">
    <div
      ref="row"
      class="chips scroll-px-20 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      :class="{ 'more-left': !atStart, 'more-right': !atEnd }"
      @scroll.passive="measure"
    >
      <div class="mx-auto flex w-max gap-2 p-1">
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
    </div>
    <!-- For a mouse only: the Tab key already reaches every chip. -->
    <IconButton
      v-if="!atStart"
      label="Previous categories"
      tabindex="-1"
      aria-hidden="true"
      class="absolute top-1 left-0 [@media(hover:none)]:hidden"
      @click="page(-1)"
    >
      <ChevronLeft class="size-5" />
    </IconButton>
    <IconButton
      v-if="!atEnd"
      label="More categories"
      tabindex="-1"
      aria-hidden="true"
      class="absolute top-1 right-0 [@media(hover:none)]:hidden"
      @click="page(1)"
    >
      <ChevronRight class="size-5" />
    </IconButton>
  </nav>
</template>

<style scoped>
/* A side with more chips: nothing under the arrow, then a fade. */
.chips {
  --under: 3.25rem;
  --l0: 0rem;
  --l1: 0rem;
  --r0: 0rem;
  --r1: 0rem;
  mask-image: linear-gradient(
    to right,
    transparent var(--l0),
    #000 var(--l1),
    #000 calc(100% - var(--r1)),
    transparent calc(100% - var(--r0))
  );
}
.more-left {
  --l0: var(--under);
  --l1: calc(var(--under) + 2rem);
}
.more-right {
  --r0: var(--under);
  --r1: calc(var(--under) + 2rem);
}
@media (hover: none) {
  .chips {
    --under: 0rem;
  }
}
</style>
