// A row that scrolls sideways: whether it has more to show on each side, and a
// move that respects reduced motion. Used by the Store's category chips and
// pack rows, which draw their own arrows.
import { onMounted, onUnmounted, ref, type Ref } from "vue";

export function useSideScroll(row: Ref<HTMLElement | null>) {
  const overflows = ref(false);
  const atStart = ref(true);
  const atEnd = ref(true);

  function measure() {
    const el = row.value;
    // No width while the row is hidden. The observer fires again when it shows.
    if (!el || !el.clientWidth) return;
    const max = el.scrollWidth - el.clientWidth;
    overflows.value = max > 1;
    atStart.value = el.scrollLeft <= 1;
    atEnd.value = el.scrollLeft >= max - 1;
  }

  function moveBy(left: number) {
    const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
    row.value?.scrollBy({ left, behavior: still ? "instant" : "smooth" });
  }

  let observer: ResizeObserver | undefined;
  onMounted(() => {
    const el = row.value;
    if (!el) return;
    observer = new ResizeObserver(measure);
    observer.observe(el);
    // The content can change width on its own, for example when a font loads.
    if (el.firstElementChild) observer.observe(el.firstElementChild);
  });
  onUnmounted(() => observer?.disconnect());

  return { overflows, atStart, atEnd, measure, moveBy };
}
