<script setup lang="ts">
// One app as a row: a large icon, the name, one line of the description and one
// category tag. The whole row is a link to the app page (/store/:id). An app the
// user already has shows an Open button on hover.
import { toRef } from "vue";
import { RouterLink } from "vue-router";
import type { CatalogEntry } from "../api";
import { useAppInstances } from "../useInstall";
import AppIcon from "@/components/ui/AppIcon.vue";
import Tag from "@/components/ui/Tag.vue";
import StoreOpenButton from "./StoreOpenButton.vue";

const props = defineProps<{
  app: CatalogEntry;
  // category is the label of the app's first category.
  category?: string;
}>();
const { openInstance } = useAppInstances(toRef(() => props.app.id));
</script>

<template>
  <div class="group relative min-w-0">
    <RouterLink
      :to="`/store/${encodeURIComponent(app.id)}`"
      class="flex min-w-0 items-start gap-4 rounded-2xl focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-selection"
      :title="`View ${app.name}`"
    >
      <AppIcon
        :url="app.icon_url"
        :glyph="app.icon_glyph"
        class="size-24 transition-transform duration-300 ease-spring group-hover:scale-[1.04] motion-reduce:transform-none motion-reduce:transition-none"
      />
      <span class="block min-w-0 flex-1 pt-1.5">
        <span class="block truncate text-lg font-bold text-foreground">{{ app.name }}</span>
        <span v-if="app.short_description" class="mt-1.5 block truncate text-xs/4 font-medium text-muted-foreground">
          {{ app.short_description }}
        </span>
        <Tag v-if="category" class="mt-3 max-w-full truncate">{{ category }}</Tag>
      </span>
    </RouterLink>
    <StoreOpenButton v-if="openInstance" :name="app.name" :url="openInstance.url" class="right-2 bottom-0" />
  </div>
</template>
