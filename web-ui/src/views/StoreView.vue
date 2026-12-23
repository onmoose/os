<script setup lang="ts">
// Store: browse the catalog through the brain's segmented store routes
// rather than loading the whole catalog and filtering client-side. The landing
// asks the brain for /catalog/home (the categories present on this box, the
// authored landing sections, and the older spotlight, groups and featured
// row), a category chip asks for /catalog/category?name=…, and typing asks
// /catalog/search?q=…. Every request stays same-origin on the brain, which
// serves these from the snapshot it holds, never the public catalog service
// directly (AUTH_AND_ACCESS.md: the box UI stays box-identity-gated).
//
// The three views are mutually exclusive entry points: a non-empty search field wins
// over a selected category, which wins over the landing. Selecting a chip clears
// the search, and vice versa, so the grid always reflects exactly one of them.
// Category and search are both *filtered* views (components/StoreResults.vue).
//
// The landing (docs/specs/APP_STORE.md # Landing page) is drawn from the
// authored sections, in the order the catalog sends them:
//   - search: the suggestions under the search field (StoreSearch), which sits
//     in the top bar;
//   - discover: the banner (StoreDiscover);
//   - updated: the newest apps as cover cards (StoreAppCard), which the brain
//     picks by their date;
//   - popular: the store editors' list as app rows (StoreAppRow), up to four
//     to a line;
//   - intents and packs: a row of pack cards (StorePackRow);
//   - categories: one shelf per group, with "Show all" (StoreCategories).
// The category chips sit under the banner, or first when there is none. A
// category view replaces everything below the chips, so the banner and the
// chips stay put. A search hides the banner too.
//
// A catalog with no sections gets the older landing, in three steps so it is
// never blank: the spotlight as a banner and the category groups, then the flat
// Featured row, then a plain "pick a category or search" line.
//
// Door 2 (custom-container install) is admin-only and sits as a "Custom app"
// link at the bottom of the page, never in the browse grid (DASHBOARD.md
// # Door-2). Members never see it.
import { computed, nextTick, onUnmounted, ref, watch } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { PackageOpen } from "lucide-vue-next";
import { useAuth } from "../auth";
import {
  api,
  type CatalogEntry,
  type CatalogHome,
  type CatalogCategory,
  type CatalogSearchResult,
  type HomeSection,
} from "../api";
import StoreAppCard from "../components/StoreAppCard.vue";
import StoreAppRow from "../components/StoreAppRow.vue";
import StoreSearch from "../components/StoreSearch.vue";
import StoreDiscover from "../components/StoreDiscover.vue";
import StoreCategoryChips from "../components/StoreCategoryChips.vue";
import StorePackRow from "../components/StorePackRow.vue";
import StoreResults from "../components/StoreResults.vue";
import StoreCategories from "../components/StoreCategories.vue";
import Card from "@/components/ui/Card.vue";
import Heading from "@/components/ui/Heading.vue";
import Notice from "@/components/ui/Notice.vue";
import Spinner from "@/components/ui/Spinner.vue";

const { currentUser } = useAuth();
const isAdmin = computed(() => currentUser.value?.role === "admin");

// Free-text query and the active category chip ("recommended" = the landing).
// They are exclusive: selecting a chip clears the search, so mode() resolves
// to one view. "recommended" is never a user-visible chip, and it can't
// collide with a real category id.
const query = ref("");
const activeCategory = ref("recommended");

// Debounced search term feeding the search request: each keystroke would otherwise
// round-trip to the brain, so we wait for a short pause in typing. mode() keys off
// the live query (the view switches immediately); the request keys off searchTerm.
const searchTerm = ref("");
let debounce: ReturnType<typeof setTimeout> | undefined;
watch(query, (q) => {
  // Typing drops the active chip immediately (not debounced: mode() already
  // switches to "search" on the same tick), so a category never lingers under
  // a cleared search field and pops back in once the query empties out again.
  if (q.trim() !== "") activeCategory.value = "recommended";
  clearTimeout(debounce);
  debounce = setTimeout(() => {
    searchTerm.value = q.trim();
  }, 200);
});
onUnmounted(() => clearTimeout(debounce));

const mode = computed<"home" | "category" | "search">(() => {
  if (query.value.trim() !== "") return "search";
  if (activeCategory.value !== "recommended") return "category";
  return "home";
});

// Landing. Always enabled: it backs the chip row in every mode, so it is the
// one request the store cannot render without.
const home = useQuery({
  queryKey: ["catalog", "home"],
  queryFn: () => api.get<CatalogHome>("/catalog/home"),
});

// One category's apps. Fetched only while a chip is active.
const category = useQuery({
  queryKey: ["catalog", "category", activeCategory],
  queryFn: () =>
    api.get<CatalogCategory>(`/catalog/category?name=${encodeURIComponent(activeCategory.value)}`),
  enabled: computed(() => mode.value === "category"),
});

// Search results: apps, then packs. Fetched once the debounced term is non-empty.
const search = useQuery({
  queryKey: ["catalog", "search", searchTerm],
  queryFn: () =>
    api.get<CatalogSearchResult>(`/catalog/search?q=${encodeURIComponent(searchTerm.value)}`),
  enabled: computed(() => mode.value === "search" && searchTerm.value !== ""),
});

// Chips: the categories the landing advertised for this box, in authored order.
const categories = computed(() => home.data.value?.categories ?? []);

// --- the sectioned landing ---------------------------------------------------

// The authored sections, minus any after the first search section: one search
// box per page.
const sections = computed<HomeSection[]>(() => {
  const out: HomeSection[] = [];
  let searchSeen = false;
  for (const s of home.data.value?.sections ?? []) {
    if (s.type === "search") {
      if (searchSeen) continue;
      searchSeen = true;
    }
    out.push(s);
  }
  return out;
});
const hasSections = computed(() => sections.value.length > 0);

const suggestions = computed(() => sections.value.find((s) => s.type === "search")?.suggestions ?? []);
// The chips go right after the banner.
const chipsAfter = computed(() => sections.value.findIndex((s) => s.type === "discover" && (s.slides?.length ?? 0) > 0));

const labels = computed(() => Object.fromEntries(categories.value.map((c) => [c.id, c.label])));

// Every app the store lists, for a categories section: a shelf shows the
// group's picked apps first, then the category's other apps. Fetched only
// when the landing has such a section.
const allAppsQuery = useQuery({
  queryKey: ["catalog", "list"],
  queryFn: () => api.get<{ apps: CatalogEntry[] }>("/catalog"),
  enabled: computed(() => sections.value.some((s) => s.type === "categories")),
});
const allApps = computed(() => allAppsQuery.data.value?.apps ?? []);

function tagOf(a: CatalogEntry) {
  const id = a.categories?.[0];
  return id ? labels.value[id] : undefined;
}

function packHeading(s: HomeSection) {
  return s.title || (s.type === "intents" ? "I want to…" : "Starter packs");
}
// A suggestion chip (or Enter) fills the search field and searches at once, with
// no debounce.
function suggest(s: string) {
  query.value = s;
  clearTimeout(debounce);
  searchTerm.value = s.trim();
}

// --- the older landing -------------------------------------------------------

// The spotlight app and its category groups, for a catalog with no sections.
// The spotlight is drawn as a banner with one slide.
const spotlightSlides = computed(() => {
  const app = home.data.value?.spotlight;
  return app ? [{ app, size: "hero" }] : [];
});
const homeGroups = computed(() => home.data.value?.groups ?? []);
const hasCuratedHome = computed(() => spotlightSlides.value.length > 0 || homeGroups.value.length > 0);

// Featured row: landing-only, and only as a fallback when the older landing
// has no spotlight or groups either.
const featured = computed<CatalogEntry[]>(() => {
  if (mode.value === "home" && !hasCuratedHome.value) return home.data.value?.featured ?? [];
  return [];
});

// --- the filtered views ------------------------------------------------------

const resultsMode = computed(() => (mode.value === "search" ? "search" : "category"));
const resultApps = computed<CatalogEntry[]>(() => {
  if (mode.value === "category") return category.data.value?.apps ?? [];
  if (mode.value === "search") return search.data.value?.apps ?? [];
  return [];
});
const resultPacks = computed(() => (mode.value === "search" ? (search.data.value?.packs ?? []) : []));

// resultsLoading covers the debounce gap (query typed, term not yet caught up)
// and the in-flight fetch, so the results show "Loading…" instead of flashing
// the no-matches state for a keystroke.
const resultsLoading = computed(() => {
  if (mode.value === "search") return searchTerm.value !== query.value.trim() || search.isFetching.value;
  if (mode.value === "category") return category.isLoading.value;
  return false;
});
const resultsError = computed<string | null>(() => {
  const q = mode.value === "search" ? search : mode.value === "category" ? category : null;
  if (!q?.isError.value) return null;
  return (q.error.value as Error)?.message ?? "";
});

// The catalog is genuinely empty (never synced, or nothing published for this box)
// when the landing carries nothing to draw: no categories, no sections, no
// spotlight, no groups and no featured apps. Apps with no categories can still
// fill sections, so categories alone do not say the store is empty.
const catalogEmpty = computed(() => {
  const h = home.data.value;
  return (
    !home.isLoading.value &&
    (h?.categories?.length ?? 0) === 0 &&
    (h?.sections?.length ?? 0) === 0 &&
    !h?.spotlight &&
    (h?.groups?.length ?? 0) === 0 &&
    (h?.featured?.length ?? 0) === 0
  );
});

// activeCategoryLabel is the heading for the category view. The category payload
// carries its own authored label, so this prefers that and only falls back to the
// chip list while the request is in flight.
const activeCategoryLabel = computed(
  () =>
    category.data.value?.label ??
    categories.value.find((c) => c.id === activeCategory.value)?.label ??
    activeCategory.value,
);

// selectedChip is the chip shown as selected: "" for All. A search in progress
// de-selects every chip.
const selectedChip = computed(() => {
  if (mode.value === "search") return null;
  return mode.value === "category" ? activeCategory.value : "";
});

// Clicking a chip selects it; clicking the already-active chip, or All, goes
// back to the landing. Picking a chip drops the search.
function selectCategory(id: string) {
  activeCategory.value = !id || selectedChip.value === id ? "recommended" : id;
  query.value = "";
  searchTerm.value = "";
}

// --- scrolling ---------------------------------------------------------------

// The search field floats over the page, so a search may start far down it.
// The results are at the top.
const page = ref<HTMLElement | null>(null);
watch(mode, (m) => {
  if (m === "search") page.value?.closest("main")?.scrollTo({ top: 0 });
});

// "Show all" is far down the page: go back to the top, where the category shows
// under the chips, and move focus to its title.
async function openCategory(id: string) {
  selectCategory(id);
  await nextTick();
  page.value?.closest("main")?.scrollTo({ top: 0 });
  page.value?.querySelector<HTMLElement>("[data-results-title]")?.focus({ preventScroll: true });
}

// Reset both filters back to the landing.
function clearFilters() {
  query.value = "";
  searchTerm.value = "";
  activeCategory.value = "recommended";
}
</script>

<template>
  <!-- On wide screens the page leaves room at the sides for the banner's
       neighbours and arrows. -->
  <div ref="page" class="mx-auto flex w-full flex-col gap-8 pt-2 min-[56.3125rem]:max-w-[calc(100vw-12rem)]">
    <h1 class="sr-only">Store</h1>
    <StoreSearch v-model="query" :suggestions="suggestions" @search="suggest" />

    <p v-if="home.isLoading.value" role="status" class="flex items-center justify-center gap-2 py-16 text-sm text-muted-foreground">
      <Spinner /> Loading…
    </p>
    <Notice v-else-if="home.isError.value" tone="error" role="alert">
      Couldn't load the catalog. {{ (home.error.value as Error)?.message }}
    </Notice>

    <!-- Empty catalog: nothing to browse yet (never synced / nothing published). -->
    <Card v-else-if="catalogEmpty" class="flex flex-col items-center gap-2 rounded-4xl px-6 py-16 text-center">
      <PackageOpen class="size-8 text-muted-foreground" aria-hidden="true" />
      <h2 class="text-base font-bold">No apps in the catalog yet</h2>
      <p class="text-sm text-muted-foreground">Check back soon. The catalog is still filling out.</p>
    </Card>

    <!-- The sectioned landing. -->
    <template v-else-if="hasSections">
      <StoreCategoryChips
        v-if="chipsAfter < 0 && categories.length"
        :categories="categories"
        :selected="selectedChip"
        @select="selectCategory"
      />
      <template v-for="(sec, i) in sections" :key="i">
        <StoreDiscover
          v-if="sec.type === 'discover'"
          v-show="mode !== 'search'"
          :title="sec.title || 'Discover'"
          :slides="sec.slides ?? []"
          :visible="mode !== 'search'"
        />

        <!-- Recently updated: cover cards in the shelves' grid. -->
        <section
          v-else-if="sec.type === 'updated' && sec.apps?.length"
          v-show="mode === 'home'"
          class="flex flex-col gap-6 pt-6"
        >
          <Heading :level="3" class="min-w-0 break-words">{{ sec.title || "Recently updated" }}</Heading>
          <div class="grid grid-cols-[repeat(auto-fill,minmax(min(240px,100%),1fr))] gap-x-4 gap-y-10">
            <StoreAppCard v-for="a in sec.apps" :key="a.id" :app="a" />
          </div>
        </section>

        <!-- Popular: app rows. A column is never narrower than a quarter of
             the line, so there are at most four. -->
        <section
          v-else-if="sec.type === 'popular' && sec.apps?.length"
          v-show="mode === 'home'"
          class="flex flex-col gap-6 pt-6"
        >
          <Heading :level="3" class="min-w-0 break-words">{{ sec.title || "Popular" }}</Heading>
          <div class="grid grid-cols-[repeat(auto-fill,minmax(max(min(240px,100%),calc((100%-3rem)/4)),1fr))] gap-x-4 gap-y-10">
            <StoreAppRow v-for="a in sec.apps" :key="a.id" :app="a" :category="tagOf(a)" />
          </div>
        </section>

        <!-- Intents and packs: pack cards that open the pack page. -->
        <StorePackRow
          v-else-if="(sec.type === 'intents' || sec.type === 'packs') && sec.packs?.length"
          v-show="mode === 'home'"
          class="pt-6"
          :title="packHeading(sec)"
          :packs="sec.packs"
        />

        <StoreCategories
          v-else-if="sec.type === 'categories'"
          v-show="mode === 'home'"
          class="pt-6"
          :groups="sec.groups ?? []"
          :apps="allApps"
          :apps-error="allAppsQuery.isError.value"
          @retry="allAppsQuery.refetch()"
          @open="openCategory"
        />

        <StoreCategoryChips
          v-if="i === chipsAfter && categories.length"
          :categories="categories"
          :selected="selectedChip"
          @select="selectCategory"
        />
      </template>
    </template>

    <!-- The older landing, for a catalog with no sections. -->
    <template v-else>
      <StoreDiscover
        v-if="spotlightSlides.length"
        v-show="mode !== 'search'"
        title="Spotlight"
        :slides="spotlightSlides"
        :visible="mode !== 'search'"
      />
      <StoreCategoryChips v-if="categories.length" :categories="categories" :selected="selectedChip" @select="selectCategory" />

      <template v-if="mode === 'home'">
        <StoreCategories v-if="homeGroups.length" class="pt-6" :groups="homeGroups" :apps="[]" @open="openCategory" />

        <!-- Featured row: the fallback when there is no spotlight and no group. -->
        <section v-else-if="featured.length" class="flex flex-col gap-6 pt-6">
          <Heading :level="3">Featured</Heading>
          <div class="grid grid-cols-[repeat(auto-fill,minmax(min(240px,100%),1fr))] gap-x-4 gap-y-10">
            <StoreAppCard v-for="c in featured" :key="c.id" :app="c" />
          </div>
        </section>

        <p v-else-if="!hasCuratedHome" class="text-center text-sm text-muted-foreground">Pick a category or search to browse apps.</p>
      </template>
    </template>

    <StoreResults
      v-if="mode !== 'home' && !home.isLoading.value && !home.isError.value && !catalogEmpty"
      :mode="resultsMode"
      :apps="resultApps"
      :packs="resultPacks"
      :label="activeCategoryLabel"
      :labels="labels"
      :loading="resultsLoading"
      :error="resultsError"
      @clear="clearFilters"
    />

    <RouterLink
      v-if="isAdmin"
      to="/store/custom"
      class="mt-10 self-center rounded-full text-sm font-medium text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-selection"
    >
      Custom app
    </RouterLink>
  </div>
</template>
