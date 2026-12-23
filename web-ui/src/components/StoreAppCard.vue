<script setup lang="ts">
// One app as a cover card: the cover, then the icon, the name and one line of
// the description. The whole card is a link to the app page (/store/:id), where
// Install lives. An app the user already has shows an Open button on hover. The
// parent sets the grid.
import { toRef } from "vue";
import { RouterLink } from "vue-router";
import type { CatalogEntry } from "../api";
import { useAppInstances } from "../useInstall";
import AppIcon from "@/components/ui/AppIcon.vue";
import StoreCover from "./StoreCover.vue";
import StoreOpenButton from "./StoreOpenButton.vue";

const props = defineProps<{ app: CatalogEntry }>();
const { openInstance } = useAppInstances(toRef(() => props.app.id));
</script>

<template>
  <div class="group relative min-w-0">
    <RouterLink
      :to="`/store/${encodeURIComponent(app.id)}`"
      class="block min-w-0 rounded-xl focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-selection"
      :title="`View ${app.name}`"
    >
      <StoreCover
        :app="app"
        class="transition-transform duration-400 ease-spring group-hover:scale-[1.02] motion-reduce:transform-none motion-reduce:transition-none"
      />
      <span class="mt-4 flex items-center gap-3">
        <AppIcon :url="app.icon_url" :glyph="app.icon_glyph" />
        <!-- The words make room for the Open button while it shows. -->
        <span class="block min-w-0 flex-1" :class="openInstance ? 'group-focus-within:pr-18 group-hover:pr-18' : ''">
          <span class="block truncate text-base/5 font-bold text-foreground">{{ app.name }}</span>
          <span v-if="app.short_description" class="mt-0.5 block truncate text-xs/4 font-medium text-muted-foreground">
            {{ app.short_description }}
          </span>
        </span>
      </span>
    </RouterLink>
    <StoreOpenButton v-if="openInstance" :name="app.name" :url="openInstance.url" class="right-0 bottom-[9px]" />
  </div>
</template>
