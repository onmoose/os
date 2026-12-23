<script setup lang="ts">
// StorePackApp: one app on a pack page: its icon, name and tagline (a link to
// the app page), and its own Install button. The button runs that app's
// normal install flow (useStartInstall), the same as Install on the app page:
// the user installs a pack one app at a time. An app the caller already has
// shows Open instead, and an app this box cannot install shows why, as on the
// app page.
import { toRef } from "vue";
import { RouterLink } from "vue-router";
import type { CatalogEntry } from "../api";
import { useAppInstances, useStartInstall } from "../useInstall";
import HealthGated from "./HealthGated.vue";
import Spinner from "@/components/ui/Spinner.vue";
import AppIcon from "@/components/ui/AppIcon.vue";
import Button from "@/components/ui/Button.vue";

const props = defineProps<{ app: CatalogEntry }>();
const manifestId = toRef(() => props.app.id);

const { installing, openInstance } = useAppInstances(manifestId);
// An app too big for this box keeps Install, disabled, as on the App page. Why
// is said on the App page only, not in the store (#599).
const { planQuery, unavailable, tooBig, goInstall, pending } = useStartInstall(manifestId);

</script>

<template>
  <li class="flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:gap-4 sm:p-5">
    <RouterLink :to="`/store/${encodeURIComponent(app.id)}`" class="group flex min-w-0 flex-1 items-center gap-4">
      <AppIcon :url="app.icon_url" :glyph="app.icon_glyph" class="size-16" />
      <div class="min-w-0 flex-1">
        <div class="truncate text-lg/[1.4375rem] font-bold text-foreground">{{ app.name }}</div>
        <div v-if="app.short_description" class="mt-1 text-[0.8125rem]/4 font-medium break-words text-muted-foreground">{{ app.short_description }}</div>
      </div>
    </RouterLink>

    <div class="flex shrink-0 items-center gap-2 sm:justify-end">
      <Button
        v-if="openInstance"
        as="a"
        :href="openInstance.url"
        target="_blank"
        rel="noopener"
      >
        Open
      </Button>
      <HealthGated
        v-else-if="!unavailable || tooBig"
        blocks="apps"
      >
        <Button
          :disabled="tooBig || installing || pending || planQuery.isPending.value"
          @click="goInstall()"
        >
          <Spinner v-if="installing || pending || planQuery.isPending.value" />
          {{ installing ? 'Installing…' : pending ? 'Starting…' : 'Install' }}
        </Button>
      </HealthGated>
      <p v-if="unavailable && !tooBig" class="max-w-xs text-sm text-muted-foreground">{{ unavailable }}</p>
    </div>
  </li>
</template>
