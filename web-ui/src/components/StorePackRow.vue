<script setup lang="ts">
// StorePackRow: one packs section of the landing: its heading and a row of pack
// cards that scrolls sideways. When the cards do not fit, previous and next
// buttons sit on the heading line, for a mouse with no sideways wheel. A touch
// screen swipes instead, so it has no buttons.
import { nextTick, onMounted, onUnmounted, ref, watch } from "vue";
import { ChevronLeft, ChevronRight } from "lucide-vue-next";
import type { CatalogPack } from "../api";
import Button from "@/components/ui/Button.vue";
import Heading from "@/components/ui/Heading.vue";
import StorePackCard from "./StorePackCard.vue";

const props = defineProps<{ title: string; packs: CatalogPack[] }>();

const row = ref<HTMLElement | null>(null);
const overflows = ref(false);
const atStart = ref(true);
const atEnd = ref(false);

function measure() {
  const el = row.value;
  // No width while the landing is hidden. The observer fires again when it shows.
  if (!el || !el.clientWidth) return;
  const max = el.scrollWidth - el.clientWidth;
  overflows.value = max > 1;
  atStart.value = el.scrollLeft <= 1;
  atEnd.value = el.scrollLeft >= max - 1;
}

// scroll moves by the number of whole cards that fit, and at least one.
function scroll(direction: -1 | 1) {
  const el = row.value;
  const card = el?.firstElementChild as HTMLElement | null;
  if (!el || !card) return;
  const gap = parseFloat(getComputedStyle(el).columnGap) || 0;
  const step = card.offsetWidth + gap;
  const cards = Math.max(1, Math.floor((el.clientWidth + gap) / step));
  const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
  el.scrollBy({ left: direction * cards * step, behavior: still ? "instant" : "smooth" });
}

let observer: ResizeObserver | undefined;
onMounted(() => {
  observer = new ResizeObserver(measure);
  if (row.value) observer.observe(row.value);
});
onUnmounted(() => observer?.disconnect());
watch(() => props.packs, () => nextTick(measure));
</script>

<template>
  <section class="flex flex-col gap-6">
    <div class="flex items-center justify-between gap-4">
      <Heading :level="3" class="min-w-0 break-words">{{ title }}</Heading>
      <!-- aria-disabled, not disabled: a button that reaches its end keeps the
           keyboard focus. The negative margin keeps the heading line's height. -->
      <div v-if="overflows" class="-my-2 flex shrink-0 gap-2 [@media(hover:none)]:hidden">
        <Button
          type="button"
          variant="secondary"
          size="icon"
          class="aria-disabled:cursor-default aria-disabled:opacity-40"
          aria-label="Previous packs"
          :aria-disabled="atStart"
          @click="scroll(-1)"
        >
          <ChevronLeft class="size-4" aria-hidden="true" />
        </Button>
        <Button
          type="button"
          variant="secondary"
          size="icon"
          class="aria-disabled:cursor-default aria-disabled:opacity-40"
          aria-label="Next packs"
          :aria-disabled="atEnd"
          @click="scroll(1)"
        >
          <ChevronRight class="size-4" aria-hidden="true" />
        </Button>
      </div>
    </div>
    <div
      ref="row"
      class="-m-1 flex snap-x scroll-px-1 gap-4 overflow-x-auto p-1 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      @scroll.passive="measure"
    >
      <StorePackCard v-for="p in packs" :key="p.id" :pack="p" class="w-[min(30.5rem,85%)] shrink-0 snap-start" />
    </div>
  </section>
</template>
