<script setup lang="ts">
// A single app tile on Home (DASHBOARD.md # Tile). Calm by default: a large icon
// and the name, with state showing only when it is not normal. Clicking the icon
// opens a running app; on a stopped or failed app it does nothing. Stop, start
// and retry are in the app menu: right-click, or long press on touch, only for
// someone who may control the app. Marks sit on round badges at the icon's
// corners, so they read on any icon and on the wallpaper:
//   - top right:    the warning mark. Red for failed, update_failed and other
//                   trouble. Amber for needs setup (INSTALL_SETUP.md piece 4).
//                   For failed and needs setup it is a link to the app's
//                   settings, for someone who may control the app.
//   - bottom right: the public or partly public globe (hosted only).
// A stopped app is greyed out. Under the name: a caption (Failed, Service
// stopped, Updating…, or the pending action) and the failed update banner until
// a controller closes it (UPDATES.md # 6, #634). The tile does not say a new
// version is available (DECISIONS.md 2026-11-07).
import { computed } from "vue";
import { RouterLink } from "vue-router";
import { useMutation, useQueryClient } from "@tanstack/vue-query";
import { Play, RotateCw, Settings, Square, SquareArrowOutUpRight, TriangleAlert, X } from "lucide-vue-next";
import { api, type Instance } from "../api";
import { useAuth, isHosted } from "../auth";
import { failureBanner, showFailureBanner } from "../updates";
import { useAppControl } from "../useAppControl";
import AppMenuHeader from "./AppMenuHeader.vue";
import AppIcon from "./ui/AppIcon.vue";
import ContextMenu from "./ui/ContextMenu.vue";
import type { MenuItem } from "./ui/menu";

const props = defineProps<{ instance: Instance }>();
const { currentUser } = useAuth();

const running = computed(() => props.instance.state === "running");
const stopped = computed(() => props.instance.state === "stopped");
const failed = computed(() => props.instance.state === "failed" || props.instance.state === "update_failed");
const updating = computed(() => props.instance.state === "updating");

// Mirrors the brain's control gate: admins anything, members only their own
// personal instance.
const canControl = computed(
  () => currentUser.value?.role === "admin" || props.instance.scope === "personal",
);

// How open the app is, drawn as a globe in the bottom corner of the logo. Three
// states, because the manifest can keep single paths open on an otherwise closed
// app (#415):
//   - "open"    exposure=public — anyone with the link opens the whole app (#306).
//   - "partial" exposure=restricted, but the manifest declares public paths, so
//               part of the app answers anonymously. Drawn as a faded globe.
//   - "closed"  owner-only, no badge — the quiet default needs no mark.
// Hosted-only: the appliance has no public app subdomains, every app is LAN-only
// there, and exposure defaults to "public" on that profile, so an ungated badge
// would mark every tile.
const access = computed<"open" | "partial" | "closed">(() => {
  if (!isHosted()) return "closed";
  if (props.instance.exposure === "public") return "open";
  return (props.instance.public_paths ?? []).length > 0 ? "partial" : "closed";
});
const accessTitle = computed(() =>
  access.value === "open"
    ? "Public. Anyone with the link can access this app."
    : "Partly public. Some app paths are open to the public.",
);

// The warning mark is for trouble, not a deliberate stop or an update.
const showAlert = computed(() => !running.value && !stopped.value && !updating.value);
// Needs setup is a softer warning than a failure, so it gets the amber mark
// only when no failure mark is already there.
const needsSetup = computed(() => !!props.instance.needs_setup);

// The banner about a failed update, until a controller closes it (#634).
const qc = useQueryClient();
const banner = computed(() => showFailureBanner(props.instance));
const ack = useMutation({
  mutationFn: () => api.post(`/apps/${props.instance.id}/update/acknowledge`),
  onSettled: () => qc.invalidateQueries({ queryKey: ["apps"] }),
});

const { stop, start, busy } = useAppControl(() => props.instance.id);

const caption = computed(() => {
  if (stop.isPending.value) return "Stopping…";
  if (start.isPending.value) return failed.value ? "Retrying…" : "Starting…";
  if (failed.value) return "Failed";
  if (stopped.value) return "Service stopped";
  return updating.value ? "Updating…" : "";
});

const menuItems = computed<MenuItem[]>(() => {
  const items: MenuItem[] = [];
  if (running.value) {
    items.push({
      label: "Open",
      icon: SquareArrowOutUpRight,
      action: () => window.open(props.instance.url, "_blank", "noopener"),
    });
    items.push({
      label: stop.isPending.value ? "Stopping…" : "Stop service",
      icon: Square,
      disabled: busy.value,
      action: () => stop.mutate(),
    });
  } else {
    const idle = failed.value ? "Retry" : "Start service";
    const pending = failed.value ? "Retrying…" : "Starting…";
    items.push({
      label: start.isPending.value ? pending : idle,
      icon: failed.value ? RotateCw : Play,
      disabled: busy.value,
      action: () => start.mutate(),
    });
  }
  items.push({ separator: true });
  items.push({ label: "App settings", icon: Settings, to: `/settings/apps/${props.instance.id}` });
  return items;
});

// A stopped or failed tile is not a link, so it takes the focus itself and Enter
// opens its menu, as a right-click does.
const menuByKey = computed(() => !running.value && canControl.value);
function openMenu(e: KeyboardEvent) {
  if (!menuByKey.value) return;
  e.preventDefault();
  const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
  e.currentTarget?.dispatchEvent(
    new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: r.x + r.width / 2, clientY: r.y + r.height / 2 }),
  );
}

const badge = "absolute grid size-[26%] place-items-center rounded-full shadow-tile";

// The warning mark links to the app's settings for failed and needs setup, so
// nobody retries blind (#154). Otherwise it is only a mark.
const markLabel = computed(() => {
  if (!canControl.value) return "";
  if (failed.value) return `${props.instance.name} failed. Open its settings`;
  return needsSetup.value ? `${props.instance.name} needs setup. Open its settings` : "";
});
</script>

<template>
  <div class="group/tile flex min-w-0 flex-col items-center gap-2 text-center">
    <ContextMenu :items="menuItems" :disabled="!canControl">
      <div class="flex w-full flex-col items-center gap-2">
        <!-- Only a running app lifts and presses: the others do nothing on click. -->
        <div
          class="relative aspect-square w-full"
          :class="
            running &&
            'transition-[translate,scale] duration-300 ease-spring motion-reduce:transition-none motion-safe:group-hover/tile:-translate-y-1 motion-safe:group-hover/tile:scale-104 motion-safe:has-[>a:first-child:active]:scale-93!'
          "
        >
          <component
            :is="running ? 'a' : 'div'"
            :href="running ? instance.url : undefined"
            :target="running ? '_blank' : undefined"
            rel="noopener"
            class="block size-full rounded-[26.19%] focus-visible:outline-3 focus-visible:outline-offset-3 focus-visible:outline-selection"
            :title="running ? `Open ${instance.name}` : `${instance.name} is ${instance.state}`"
            :aria-label="running ? `Open ${instance.name}` : menuByKey ? `${instance.name}, ${caption || instance.state}` : undefined"
            :role="menuByKey ? 'button' : undefined"
            :aria-haspopup="menuByKey ? 'menu' : undefined"
            :tabindex="menuByKey ? 0 : undefined"
            @keydown.enter="openMenu"
            @keydown.space="openMenu"
          >
            <AppIcon
              :url="instance.icon_url"
              :glyph="instance.icon_glyph"
              class="size-full transition-shadow duration-300"
              :class="[
                running && 'group-hover/tile:shadow-tile',
                !running && !failed && 'opacity-45 grayscale',
              ]"
            />
          </component>
          <!-- Failed is tinted amber, so it does not look like a stopped app. -->
          <span
            v-if="failed"
            class="pointer-events-none absolute inset-0 rounded-[26.19%] bg-warning/25 ring-2 ring-warning ring-inset"
            aria-hidden="true"
          ></span>

          <component
            :is="markLabel ? RouterLink : 'span'"
            v-if="showAlert || needsSetup"
            :to="markLabel ? `/settings/apps/${instance.id}` : undefined"
            :aria-label="markLabel || undefined"
            :class="[
              badge,
              '-top-[4%] -right-[4%] min-h-8 min-w-8 bg-card focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection',
            ]"
          >
            <TriangleAlert
              class="size-[55%]"
              :class="showAlert ? 'text-destructive' : 'text-warning'"
              :aria-hidden="markLabel ? true : undefined"
              :aria-label="markLabel ? undefined : showAlert ? (failed ? 'Failed' : 'Needs attention') : 'Needs setup'"
            />
          </component>
          <span v-if="access !== 'closed'" :class="[badge, '-right-[4%] -bottom-[4%] min-w-6 bg-card']" :title="accessTitle">
            <!-- The globe is a mask filled with currentColor, so the one black
                 drawing takes the text colour. "Partly public" is the same globe
                 at 30%, so it reads as a fainter version of an open app. -->
            <span class="globe-mask block size-[60%] bg-current" :class="access === 'partial' && 'opacity-30'" />
            <span class="sr-only">{{ access === "open" ? "Public" : "Partly public" }}</span>
          </span>
        </div>

        <div class="w-full min-w-0">
          <div class="truncate text-base font-medium" :title="instance.name">{{ instance.name }}</div>
          <div v-if="caption" class="text-[0.8125rem]/4">{{ caption }}</div>
        </div>
      </div>
      <template #header>
        <AppMenuHeader :instance="instance" />
      </template>
    </ContextMenu>

    <!-- A failed update: the banner, until a controller closes it (#634). -->
    <div
      v-if="banner && canControl"
      class="flex w-full items-start gap-1 rounded-xl bg-card px-2.5 py-1.5 text-left text-xs text-warning"
      role="status"
    >
      <RouterLink :to="`/settings/apps/${instance.id}`" class="min-w-0 flex-1 hover:underline">{{ failureBanner(instance) }}</RouterLink>
      <button
        type="button"
        class="shrink-0 cursor-pointer rounded-full p-1 hover:bg-muted"
        aria-label="Close"
        :disabled="ack.isPending.value"
        @click="ack.mutate()"
      >
        <X class="size-3" />
      </button>
    </div>
  </div>
</template>

<style scoped>
/* The globe badge. The PNG is black line art on transparency, so it is used as a
   MASK filled with currentColor rather than drawn as an image — that way it takes
   the badge's text colour. Vite resolves the
   relative url() at build time and hashes the asset. */
.globe-mask {
  -webkit-mask-image: url("../assets/globe.png");
  mask-image: url("../assets/globe.png");
  -webkit-mask-size: contain;
  mask-size: contain;
  -webkit-mask-repeat: no-repeat;
  mask-repeat: no-repeat;
  -webkit-mask-position: center;
  mask-position: center;
}

</style>
