<script setup lang="ts">
// Home = the app launcher (DASHBOARD.md # the home screen is the app launcher).
// A grid of tiles grouped into two sections:
//   - Household — shared instances the user is permitted to open.
//   - Yours — the current user's personal instances.
// The brain already scopes GET /apps per caller (household + own personal;
// admins additionally see others' personal). The home screen deliberately
// shows only Household + *my* Yours, so we filter personal tiles to the
// current user — other members' personal instances never appear here even for
// an admin (DASHBOARD.md: "they never see other members' personal instances").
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

const { currentUser, singleUserMode } = useAuth();

// Active health issues (admin-only query; empty for members) — the banner's
// click target lands here (#health-issues). Lists every active issue, including
// warnings the global banner doesn't surface (HEALTH.md # Display).
const { activeIssues } = useHealth();

const apps = useQuery({
  queryKey: ["apps"],
  queryFn: () => api.get<{ apps: Instance[] }>("/apps"),
});

const all = computed(() => apps.data.value?.apps ?? []);
const household = computed(() => all.value.filter((a) => a.scope === "household"));
const yours = computed(() =>
  all.value.filter((a) => a.scope === "personal" && a.owner_user_id === currentUser.value?.id),
);
const empty = computed(() => household.value.length === 0 && yours.value.length === 0);
const groups = computed(() =>
  [
    { label: "Household", apps: household.value },
    { label: "Yours", apps: yours.value },
  ].filter((g) => g.apps.length > 0),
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
    <Card v-else-if="empty" class="mx-auto mt-10 flex w-full max-w-sm flex-col items-center gap-4 rounded-3xl p-8 text-center">
      <p class="text-lg font-bold">No apps yet.</p>
      <Button :as="RouterLink" to="/store" size="lg">Browse the Store</Button>
    </Card>

    <template v-else>
      <!-- Text here sits on the wallpaper, so it uses the foreground colour.
           The heading is inside the grid, so it lines up with the first column. -->
      <section
        v-for="g in groups"
        :key="g.label"
        class="grid justify-center gap-x-4 gap-y-6 [--cols:2] min-[360px]:[--cols:3] md:gap-x-8 md:[--cols:4] xl:gap-x-12 xl:[--cols:6]"
        style="grid-template-columns: repeat(var(--cols), minmax(0, 10.5rem))"
        :aria-label="singleUserMode ? 'Apps' : g.label"
      >
        <h2 v-if="!singleUserMode" class="col-span-full text-lg font-bold">{{ g.label }}</h2>
        <AppTile v-for="a in g.apps" :key="a.id" :instance="a" />
      </section>
    </template>
  </div>
</template>
