<script setup lang="ts">
// Home = the app launcher (DASHBOARD.md # the home screen is the app launcher).
// One grid of tiles in the order GET /apps returns: shared (household) apps and
// the current user's own personal apps. The brain also sends admins other
// people's personal apps, so we filter those out: they never appear on Home.
import { computed } from "vue";
import { RouterLink } from "vue-router";
import { useQuery } from "@tanstack/vue-query";
import { api, type Instance } from "../api";
import { useAuth } from "../auth";
import { useHealth } from "../useHealth";
import { relativeTime } from "../utils";
import AppTile from "../components/AppTile.vue";
import Button from "../components/ui/Button.vue";
import Card from "../components/ui/Card.vue";
import Tag from "../components/ui/Tag.vue";

const { currentUser } = useAuth();

// Active health issues (admin-only query; empty for members) — the banner's
// click target lands here (#health-issues). Lists every active issue, including
// warnings the global banner doesn't surface (HEALTH.md # Display).
const { activeIssues } = useHealth();

const apps = useQuery({
  queryKey: ["apps"],
  queryFn: () => api.get<{ apps: Instance[] }>("/apps"),
});

const shown = computed(() =>
  (apps.data.value?.apps ?? []).filter(
    // An app that never had a working version has nothing to open (#727).
    (a) => !a.unpublished && (a.scope === "household" || (a.scope === "personal" && a.owner_user_id === currentUser.value?.id)),
  ),
);

// error and critical both read as red; the tag's word tells them apart.
const sevClass: Record<string, string> = {
  warning: "bg-warning/10 text-warning",
  error: "bg-destructive/10 text-destructive",
  critical: "bg-destructive/10 text-destructive",
};
</script>

<template>
  <div class="space-y-10 pt-2 md:pt-8">
    <!-- Active health issues (HEALTH.md # Display, the inline issues list). The
         degraded-mode banner links here; shows the full active set, warnings
         included. Admin-only (the query is gated), so members never see it. -->
    <section v-if="activeIssues.length" id="health-issues" class="mx-auto w-full max-w-3xl scroll-mt-24 space-y-3">
      <h2 class="text-lg font-bold">System health</h2>
      <ul class="space-y-2">
        <Card
          v-for="i in activeIssues"
          :key="`${i.id} ${i.instance_key ?? ''}`"
          as="li"
          class="flex items-start gap-3 px-4 py-3"
        >
          <div class="min-w-0 flex-1">
            <div class="font-medium">{{ i.summary }}</div>
            <div v-if="i.details" class="mt-0.5 text-sm text-muted-foreground">{{ i.details }}</div>
            <div class="mt-1 flex flex-wrap gap-x-2 text-xs text-muted-foreground">
              <span class="font-mono break-all">{{ i.id }}<template v-if="i.instance_key">: {{ i.instance_key }}</template></span>
              <span aria-hidden="true">·</span>
              <span>raised {{ relativeTime(Date.parse(i.raised_at)) }}</span>
            </div>
          </div>
          <Tag :class="['shrink-0 capitalize', sevClass[i.severity]]">{{ i.severity }}</Tag>
        </Card>
      </ul>
    </section>

    <p v-if="apps.isLoading.value" class="text-center">Loading…</p>

    <!-- First arrival / empty state: invite, don't shove (DASHBOARD.md). -->
    <Card v-else-if="shown.length === 0" class="mx-auto mt-10 flex w-full max-w-sm flex-col items-center gap-4 rounded-3xl p-8 text-center">
      <p class="text-lg font-bold">No apps yet.</p>
      <Button :as="RouterLink" to="/store" size="lg">Browse the Store</Button>
    </Card>

    <!-- Text here sits on the wallpaper, so it uses the foreground colour. -->
    <section
      v-else
      class="grid justify-center gap-x-4 gap-y-6 [--cols:2] min-[360px]:[--cols:3] md:gap-x-8 md:[--cols:4] xl:gap-x-12 xl:[--cols:6]"
      style="grid-template-columns: repeat(var(--cols), minmax(0, 10.5rem))"
      aria-label="Apps"
    >
      <AppTile v-for="a in shown" :key="a.id" :instance="a" />
    </section>
  </div>
</template>
