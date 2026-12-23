<script setup lang="ts">
// Pack page (/store/packs/:id): one pack's title, description and art, and the
// apps it holds. A pack never installs in one step. Each app has its own
// Install button (StorePackApp), which runs that app's normal install flow, so
// the user installs the pack one app at a time and sees each app's own steps.
//
// The pack comes from GET /api/v1/catalog/pack?id=, which returns 404 for a
// pack this box cannot show: the catalog does not carry it, or one of its apps
// cannot run here (APP_STORE.md # Landing page).
import { computed } from "vue";
import { useRoute, RouterLink } from "vue-router";
import { useQuery } from "@tanstack/vue-query";
import { ArrowLeft } from "lucide-vue-next";
import { api, ApiError, type CatalogPack } from "../api";
import Heading from "@/components/ui/Heading.vue";
import StoreArt from "../components/StoreArt.vue";
import StorePackApp from "../components/StorePackApp.vue";
import Card from "@/components/ui/Card.vue";
import Notice from "@/components/ui/Notice.vue";
import Spinner from "@/components/ui/Spinner.vue";

const route = useRoute();
const packId = computed(() => String(route.params.id));

const packQuery = useQuery({
  queryKey: computed(() => ["catalog", "pack", packId.value]),
  queryFn: () => api.get<CatalogPack>(`/catalog/pack?id=${encodeURIComponent(packId.value)}`),
  retry: (n, err) => !(err instanceof ApiError && err.status === 404) && n < 2,
});
const pack = computed(() => packQuery.data.value ?? null);
const apps = computed(() => pack.value?.apps ?? []);
const notFound = computed(() => packQuery.error.value instanceof ApiError && packQuery.error.value.status === 404);
</script>

<template>
  <div class="flex flex-col gap-8 pt-2">
    <RouterLink
      to="/store"
      class="inline-flex w-fit items-center gap-1.5 rounded-full text-sm font-bold text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-selection"
    >
      <ArrowLeft class="size-4" aria-hidden="true" />
      Store
    </RouterLink>

    <p v-if="packQuery.isLoading.value" role="status" class="flex items-center gap-2 text-sm text-muted-foreground">
      <Spinner /> Loading…
    </p>
    <Card v-else-if="notFound" class="rounded-4xl px-6 py-16 text-center text-sm text-muted-foreground">
      This pack is not available on this box.
    </Card>
    <Notice v-else-if="packQuery.isError.value" tone="error" role="alert">
      Couldn't load this pack. {{ (packQuery.error.value as Error)?.message }}
    </Notice>

    <template v-else-if="pack">
      <header class="grid gap-6 lg:grid-cols-[1fr_30rem] lg:items-center">
        <div class="flex min-w-0 flex-col gap-3">
          <h1 class="text-[2rem]/10 font-medium text-balance break-words">{{ pack.title }}</h1>
          <p v-if="pack.description" class="text-base/snug break-words text-muted-foreground">{{ pack.description }}</p>
        </div>
        <div class="relative aspect-[488/300] overflow-hidden rounded-4xl">
          <StoreArt :id="pack.id" :url="pack.illustration_url" :apps="apps" centered />
        </div>
      </header>

      <section class="flex flex-col gap-3">
        <Heading :level="3">In this pack</Heading>
        <p class="text-sm text-muted-foreground">Install the apps one at a time. Each one asks only what it needs.</p>
        <Card as="ul" class="flex flex-col divide-y divide-border rounded-4xl px-2">
          <StorePackApp v-for="a in apps" :key="a.id" :app="a" />
        </Card>
      </section>
    </template>
  </div>
</template>
