<script setup lang="ts">
// StoreResults: the store's filtered views: one category's apps, or what a
// search found. A category shows cover cards. A search shows app rows first,
// then packs as cards that open the pack page. The "Apps" and "Packs" headings
// show only when both have results.
//
// It shows its own loading and error states, so the landing around it (the
// banner and the chips) stays put while a request runs.
import { computed } from "vue";
import { SearchX } from "lucide-vue-next";
import type { CatalogEntry, CatalogPack } from "../api";
import Button from "@/components/ui/Button.vue";
import Card from "@/components/ui/Card.vue";
import Heading from "@/components/ui/Heading.vue";
import Notice from "@/components/ui/Notice.vue";
import Spinner from "@/components/ui/Spinner.vue";
import StoreAppCard from "./StoreAppCard.vue";
import StoreAppRow from "./StoreAppRow.vue";
import StorePackCard from "./StorePackCard.vue";

const props = defineProps<{
  mode: "category" | "search";
  apps: CatalogEntry[];
  packs: CatalogPack[];
  // label is the category view's title.
  label: string;
  // labels maps a category id to its label, for a row's tag.
  labels: Record<string, string>;
  loading: boolean;
  error: string | null;
}>();
defineEmits<{ clear: [] }>();

const both = computed(() => props.apps.length > 0 && props.packs.length > 0);
const nothing = computed(() => props.apps.length === 0 && props.packs.length === 0);

function tagOf(a: CatalogEntry) {
  const id = a.categories?.[0];
  return id ? props.labels[id] : undefined;
}
</script>

<template>
  <section class="flex flex-col gap-6">
    <!-- tabindex: "Show all" moves focus here. -->
    <Heading :level="2" :class="mode === 'category' ? 'break-words outline-none' : 'sr-only'" tabindex="-1" data-results-title>
      {{ mode === "category" ? label : "Search results" }}
    </Heading>

    <p v-if="loading" role="status" class="flex items-center gap-2 text-sm text-muted-foreground">
      <Spinner /> Loading…
    </p>
    <Notice v-else-if="error !== null" tone="error" role="alert">Couldn't load the catalog. {{ error }}</Notice>

    <Card v-else-if="nothing" class="flex flex-col items-center gap-2 rounded-4xl px-6 py-16 text-center">
      <SearchX class="size-8 text-muted-foreground" aria-hidden="true" />
      <template v-if="mode === 'category'">
        <h3 class="text-base font-bold">No apps in this category</h3>
        <Button variant="secondary" class="mt-2" @click="$emit('clear')">Back to recommended</Button>
      </template>
      <template v-else>
        <h3 class="text-base font-bold">Nothing matches your search</h3>
        <p class="text-sm text-muted-foreground">Try a different search term or category.</p>
        <Button variant="secondary" class="mt-2" @click="$emit('clear')">Clear search</Button>
      </template>
    </Card>

    <template v-else>
      <template v-if="apps.length">
        <Heading v-if="both" :level="3">Apps</Heading>
        <div v-if="mode === 'category'" class="grid grid-cols-[repeat(auto-fill,minmax(min(240px,100%),1fr))] gap-x-4 gap-y-10">
          <StoreAppCard v-for="a in apps" :key="a.id" :app="a" />
        </div>
        <div v-else class="grid grid-cols-[repeat(auto-fill,minmax(min(280px,100%),1fr))] gap-x-4 gap-y-10">
          <StoreAppRow v-for="a in apps" :key="a.id" :app="a" :category="tagOf(a)" />
        </div>
      </template>
      <template v-if="packs.length">
        <Heading v-if="both" :level="3" class="pt-4">Packs</Heading>
        <div class="grid grid-cols-[repeat(auto-fill,minmax(min(400px,100%),1fr))] gap-4">
          <StorePackCard v-for="p in packs" :key="p.id" :pack="p" />
        </div>
      </template>
    </template>
  </section>
</template>
