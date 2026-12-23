<script setup lang="ts">
// StoreDiscover: the banner at the top of the Store: one slide per authored
// slide, in order. The current slide fills the content column and its
// neighbours peek in at the sides when there is room. The slides are flat and
// move together as one strip, so the gap between them never changes. A slide's
// art is its illustration_url, or a ground drawn from the app's icon.
//
// It moves on every 7 seconds. The timer is the progress bar's own animation,
// so it pauses with the bar: on hover, on focus inside, in a hidden tab and
// while the landing is hidden. With reduced motion there is no animation, so
// the banner does not move by itself.
import { computed, onMounted, onUnmounted, reactive, ref, watch } from "vue";
import { RouterLink } from "vue-router";
import { ChevronLeft, ChevronRight, Download } from "lucide-vue-next";
import type { CatalogSlide } from "../api";
import AppIcon from "@/components/ui/AppIcon.vue";

const props = defineProps<{
  title: string;
  slides: CatalogSlide[];
  // visible is false while the banner is hidden under a search.
  visible: boolean;
}>();

const count = computed(() => props.slides.length);
// The slides are drawn two or three times over, so a slide always waits outside
// the view on both sides. With each slide drawn once, the one that leaves on the
// left would have to take the place on the right while another is still in it.
const items = computed(() => {
  const copies = count.value < 2 ? 1 : count.value === 2 ? 3 : 2;
  return Array.from({ length: copies }, () => props.slides).flat();
});

const index = ref(0);
const previous = ref(0);
// moved is how many places the last move went, and its direction.
const moved = ref(0);
// round restarts the progress bar when the same bar becomes active again.
const round = ref(0);
watch(count, () => {
  index.value = 0;
  previous.value = 0;
  moved.value = 0;
});
const active = computed(() => index.value % Math.max(1, count.value));

// position is a slide's place next to the current one: 0 is the current slide,
// -1 the one on the left, 1 the one on the right.
function position(i: number, current: number) {
  const n = items.value.length;
  const d = (((i - current) % n) + n) % n;
  return d > n / 2 ? d - n : d;
}
// A slide moves with the strip, or it goes round to the other end of it, outside
// the view and with no transition.
function goesRound(i: number) {
  return position(i, index.value) !== position(i, previous.value) - moved.value;
}
function step(by: number) {
  const n = items.value.length;
  if (count.value < 2) return;
  previous.value = index.value;
  moved.value = by;
  index.value = (((index.value + by) % n) + n) % n;
  round.value++;
}
// show goes to a slide the short way round.
function show(slide: number) {
  const n = count.value;
  const by = (((slide - active.value) % n) + n) % n;
  if (by) step(by > n / 2 ? by - n : by);
}

function appHref(s: CatalogSlide) {
  return `/store/${encodeURIComponent(s.app.id)}`;
}

// Art and icons that failed to load.
const broken = reactive(new Set<string>());

// --- pausing -----------------------------------------------------------------

const hovered = ref(false);
const focused = ref(false);
const tabHidden = ref(document.hidden);
const paused = computed(() => hovered.value || focused.value || tabHidden.value || !props.visible);
const onVisibility = () => (tabHidden.value = document.hidden);
function onFocusOut(e: FocusEvent) {
  if (!(e.currentTarget as HTMLElement).contains(e.relatedTarget as Node | null)) focused.value = false;
}

// --- input -------------------------------------------------------------------

function onKey(e: KeyboardEvent) {
  // Only on the banner itself: a move from inside a slide would drop the focus.
  if (e.target !== e.currentTarget) return;
  if (e.key === "ArrowRight") step(1);
  else if (e.key === "ArrowLeft") step(-1);
  else return;
  e.preventDefault();
}

let startX: number | null = null;
let startY = 0;
// swiped stops the click that ends a mouse drag from opening a link.
let swiped = false;
function onDown(e: PointerEvent) {
  swiped = false;
  startX = e.clientX;
  startY = e.clientY;
}
function onUp(e: PointerEvent) {
  if (startX === null) return;
  const dx = e.clientX - startX;
  startX = null;
  if (Math.abs(dx) < 40 || Math.abs(dx) < Math.abs(e.clientY - startY)) return;
  swiped = true;
  step(dx < 0 ? 1 : -1);
}
function onClick(e: MouseEvent) {
  if (!swiped) return;
  swiped = false;
  e.preventDefault();
  e.stopPropagation();
}

// A sideways trackpad swipe moves one slide.
let travelled = 0;
let quiet: ReturnType<typeof setTimeout> | undefined;
let wheelDone = false;
function onWheel(e: WheelEvent) {
  if (Math.abs(e.deltaX) <= Math.abs(e.deltaY) || count.value < 2) return;
  e.preventDefault();
  clearTimeout(quiet);
  quiet = setTimeout(() => {
    travelled = 0;
    wheelDone = false;
  }, 200);
  travelled += e.deltaX;
  if (wheelDone || Math.abs(travelled) < 60) return;
  wheelDone = true;
  step(travelled > 0 ? 1 : -1);
}

// --- the room at the sides ---------------------------------------------------

// The banner spans the whole width of <main>, so the neighbours can show
// outside the content column. `side` is the room left of the column.
const root = ref<HTMLElement | null>(null);
const side = ref(0);
let observer: ResizeObserver | undefined;
onMounted(() => {
  document.addEventListener("visibilitychange", onVisibility);
  const el = root.value;
  const main = el?.closest("main");
  if (!el || !main) return;
  observer = new ResizeObserver(() => {
    if (el.offsetWidth) side.value = Math.max(0, (main.clientWidth - el.offsetWidth) / 2);
  });
  observer.observe(main);
  observer.observe(el);
});
onUnmounted(() => {
  document.removeEventListener("visibilitychange", onVisibility);
  observer?.disconnect();
  clearTimeout(quiet);
});

const peeks = computed(() => side.value >= 40);
const outsideArrows = computed(() => side.value >= 80);
</script>

<template>
  <section
    v-if="count"
    ref="root"
    role="region"
    aria-roledescription="carousel"
    :aria-label="title"
  >
    <h2 class="sr-only">{{ title }}</h2>
    <!-- The clip box. It reaches the edges of <main>, so nothing here can make
         the page scroll sideways. -->
    <div class="-my-4 overflow-hidden py-4" :style="{ marginInline: `${-side}px`, paddingInline: `${side}px` }">
      <div
        class="@container relative h-[27rem] touch-pan-y outline-offset-4 focus-visible:outline-2 focus-visible:outline-selection sm:h-[21.25rem] min-[56.3125rem]:aspect-[1248/464] min-[56.3125rem]:h-auto min-[56.3125rem]:min-h-80"
        :tabindex="count > 1 ? 0 : undefined"
        @keydown="onKey"
        @pointerenter="hovered = $event.pointerType === 'mouse'"
        @pointerleave="hovered = false"
        @focusin="focused = true"
        @focusout="onFocusOut"
        @pointerdown="onDown"
        @pointerup="onUp"
        @pointercancel="startX = null"
        @click.capture="onClick"
        @wheel="onWheel"
        @dragstart.prevent
      >
        <div :aria-live="paused ? 'polite' : 'off'">
          <article
            v-for="(s, i) in items"
            :key="i"
            role="group"
            aria-roledescription="slide"
            :aria-label="`${(i % count) + 1} of ${count}`"
            :aria-hidden="i === index ? undefined : 'true'"
            class="absolute inset-0 overflow-hidden rounded-4xl bg-[#101014] text-accent-foreground motion-reduce:transition-none"
            :class="[
              goesRound(i) ? '' : 'transition-[translate,opacity] duration-700 ease-soft',
              position(i, index) === 0 ? 'z-[1]' : 'cursor-pointer',
              position(i, index) === 0 || peeks ? 'opacity-100' : 'pointer-events-none opacity-0',
            ]"
            :style="{ translate: `calc(${position(i, index)} * (100% + 1rem))` }"
            @click="position(i, index) !== 0 && step(position(i, index))"
          >
            <!-- Art. -->
            <RouterLink
              :to="appHref(s)"
              tabindex="-1"
              aria-hidden="true"
              class="absolute inset-0 block"
              :class="i === index ? '' : 'pointer-events-none'"
            >
              <img
                v-if="s.illustration_url && !broken.has(s.illustration_url)"
                :src="s.illustration_url"
                alt=""
                class="size-full object-cover"
                decoding="async"
                @error="broken.add(s.illustration_url)"
              />
              <template v-else>
                <img
                  v-if="s.app.icon_url && !broken.has(s.app.icon_url)"
                  :src="s.app.icon_url"
                  alt=""
                  class="absolute top-1/2 right-0 w-3/4 max-w-none -translate-y-1/2 opacity-60 blur-[70px] saturate-150"
                  decoding="async"
                  @error="broken.add(s.app.icon_url)"
                />
                <AppIcon
                  :url="s.app.icon_url"
                  :glyph="s.app.icon_glyph"
                  class="absolute top-8 right-8 z-10 size-24 shadow-[0_30px_70px_-16px_#000a] sm:top-1/2 sm:right-[9%] sm:aspect-square sm:h-auto sm:w-[22%] sm:max-w-64 sm:-translate-y-1/2"
                />
              </template>
            </RouterLink>
            <!-- The dark fade that keeps the white text readable on any art. -->
            <div
              class="pointer-events-none absolute inset-0 bg-linear-to-t from-foreground/85 via-foreground/65 via-60% to-foreground/10 sm:bg-linear-to-r sm:from-foreground/75 sm:via-foreground/65 sm:via-50% sm:to-transparent sm:to-85%"
            />
            <!-- Words and button. -->
            <div
              :inert="i !== index"
              class="pointer-events-none absolute inset-0 flex flex-col items-start justify-end gap-3 px-6 pb-20 transition-opacity duration-300 sm:w-[64%] sm:justify-center sm:px-8 sm:pb-6 min-[56.3125rem]:pl-[9%]"
              :class="i === index ? 'opacity-100' : 'opacity-0'"
            >
              <h3 class="line-clamp-2 max-w-full font-display text-[2.5rem]/[1.15] font-bold break-words sm:text-[clamp(2rem,5.77cqw,4.5rem)]">
                <RouterLink :to="appHref(s)" class="pointer-events-auto rounded-md focus-visible:outline-2 focus-visible:outline-accent-foreground">
                  {{ s.headline || s.app.name }}
                </RouterLink>
              </h3>
              <p
                v-if="s.blurb || s.app.short_description"
                class="line-clamp-2 max-w-md text-lg/snug font-medium break-words min-[56.3125rem]:text-[clamp(1.0625rem,1.923cqw,1.5rem)]"
              >
                {{ s.blurb || s.app.short_description }}
              </p>
              <RouterLink
                :to="appHref(s)"
                class="pointer-events-auto mt-1 inline-flex h-[2.6875rem] max-w-full items-center gap-2 rounded-full bg-card pr-4 pl-3.5 text-base font-medium text-card-foreground transition-transform duration-200 ease-spring hover:scale-[1.04] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-foreground active:scale-[0.97] motion-reduce:transform-none motion-reduce:transition-none min-[56.3125rem]:mt-4"
              >
                <Download class="size-5 shrink-0" aria-hidden="true" />
                <span class="truncate">Install {{ s.app.name }}</span>
              </RouterLink>
            </div>
            <!-- The fade into the page on a neighbour. -->
            <div
              class="pointer-events-none absolute inset-0 to-background to-90% transition-opacity duration-500"
              :class="[
                position(i, index) < 0 ? 'bg-linear-to-l from-transparent from-5%' : 'bg-linear-to-r from-transparent from-5%',
                position(i, index) === 0 ? 'opacity-0' : 'opacity-100',
              ]"
            />
          </article>
        </div>

        <template v-if="count > 1">
          <div class="absolute bottom-3 left-5 z-[2] flex sm:bottom-4 sm:left-1/2 sm:-translate-x-1/2">
            <button
              v-for="n in count"
              :key="n"
              type="button"
              :aria-label="`Show slide ${n}`"
              :aria-current="n - 1 === active ? 'true' : 'false'"
              class="cursor-pointer rounded-md px-1 py-2.5 focus-visible:outline-2 focus-visible:outline-accent-foreground"
              @click.stop="show(n - 1)"
            >
              <span class="block h-1 overflow-hidden rounded-full bg-card/40" :class="count > 6 ? 'w-4' : 'w-6 sm:w-8'">
                <span
                  v-if="n - 1 === active"
                  :key="round"
                  class="discover-fill block h-full bg-card"
                  :style="{ animationPlayState: paused ? 'paused' : 'running' }"
                  @animationend="step(1)"
                />
              </span>
            </button>
          </div>
          <button
            v-for="d in [-1, 1]"
            :key="d"
            type="button"
            :aria-label="d < 0 ? 'Previous slide' : 'Next slide'"
            class="absolute z-[3] grid cursor-pointer place-items-center rounded-full bg-glass text-foreground backdrop-blur-md transition-transform duration-200 ease-spring hover:scale-[1.07] hover:bg-glass-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection active:scale-[0.94] motion-reduce:transform-none motion-reduce:transition-none"
            :class="
              outsideArrows
                ? ['top-[calc(50%-2.5rem)] h-20 w-12', d < 0 ? '-left-20' : '-right-20']
                : ['bottom-4 h-12 w-9 sm:h-[3.75rem]', d < 0 ? 'right-16' : 'right-5']
            "
            @click.stop="step(d)"
          >
            <component :is="d < 0 ? ChevronLeft : ChevronRight" class="size-5" aria-hidden="true" />
          </button>
        </template>
      </div>
    </div>
  </section>
</template>

<style scoped>
.discover-fill {
  transform: translateX(0);
}
@media (prefers-reduced-motion: no-preference) {
  .discover-fill {
    animation: discover-fill 7s linear forwards;
  }
}
@keyframes discover-fill {
  from {
    transform: translateX(-100%);
  }
}
</style>
