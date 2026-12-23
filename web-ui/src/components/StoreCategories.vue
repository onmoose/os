<script setup lang="ts">
// StoreCategories: one shelf per category group: the label, "Show all" (which
// opens the category) and cover cards. A shelf shows at least four apps when
// the category has them: the group's picked apps first, then the category's
// other apps in listing order.
import { computed } from "vue";
import type { CatalogEntry, HomeGroupView } from "../api";
import Heading from "@/components/ui/Heading.vue";
import Notice from "@/components/ui/Notice.vue";
import Button from "@/components/ui/Button.vue";
import StoreAppCard from "./StoreAppCard.vue";

// CATEGORY_MIN is how many apps a shelf shows.
const CATEGORY_MIN = 4;

const props = defineProps<{
  groups: HomeGroupView[];
  // apps is every app the store lists (GET /catalog), for a category's apps
  // beyond the picked ones. Empty while it loads: the picked apps show.
  apps: CatalogEntry[];
  // appsError is set when that list failed to load.
  appsError?: boolean;
}>();
defineEmits<{ retry: []; open: [id: string] }>();

const shelves = computed(() =>
  props.groups
    .map((g) => {
      const picked = g.apps ?? [];
      const ids = new Set(picked.map((a) => a.id));
      // Case-insensitive, like the brain's own category match (containsFold).
      const cat = g.category.toLowerCase();
      const rest = props.apps.filter((a) => !ids.has(a.id) && (a.categories ?? []).some((c) => c.toLowerCase() === cat));
      return {
        id: g.category,
        label: g.label,
        apps: [...picked, ...rest].slice(0, Math.max(CATEGORY_MIN, picked.length)),
        picked: picked.length,
      };
    })
    .filter((s) => s.picked > 0),
);
</script>

<template>
  <div v-if="shelves.length" class="flex flex-col gap-[4.875rem]">
    <Notice v-if="appsError" tone="error" role="status">
      <p>Couldn't load all the apps in these categories.</p>
      <Button variant="secondary" size="sm" @click="$emit('retry')">Try again</Button>
    </Notice>
    <section v-for="s in shelves" :key="s.id" class="flex flex-col gap-6">
      <div class="flex items-start justify-between gap-4">
        <Heading :level="3" class="min-w-0 break-words">{{ s.label }}</Heading>
        <button
          type="button"
          class="shrink-0 cursor-pointer rounded-full text-sm/[1.125rem] font-bold text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-selection"
          :aria-label="`Show all: ${s.label}`"
          @click="$emit('open', s.id)"
        >
          Show all
        </button>
      </div>
      <div class="grid grid-cols-[repeat(auto-fill,minmax(min(240px,100%),1fr))] gap-x-4 gap-y-10">
        <StoreAppCard v-for="a in s.apps" :key="a.id" :app="a" />
      </div>
    </section>
  </div>
</template>
