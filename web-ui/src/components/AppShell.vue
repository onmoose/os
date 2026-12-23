<script setup lang="ts">
// The signed-in chrome: the top bar floating over the routed view, and the
// wallpaper behind Home (DASHBOARD.md # the top bar, DESIGN.md # Layout). The
// SSE subscription lives here: one subscription for the whole signed-in app
// (WEB_UI.md: useEvents() at app mount), so cache invalidation works on every
// view, not just Home.
import { onMounted, ref } from "vue";
import { useRoute } from "vue-router";
import TopBar from "./TopBar.vue";
import Wallpaper from "./Wallpaper.vue";
import ToastHost from "./ToastHost.vue";
import ElevateDialog from "./ElevateDialog.vue";
import HealthBanner from "./HealthBanner.vue";
import UpdatePrompt from "./UpdatePrompt.vue";
import UpdatesToast from "./UpdatesToast.vue";
import { useEvents } from "../useEvents";

useEvents();
const route = useRoute();

// Views mount only after the shell is in the document, so a view can teleport
// into the top bar (#topbar-center) from its first render.
const ready = ref(false);
onMounted(() => (ready.value = true));
</script>

<template>
  <div class="flex h-full flex-col">
    <Wallpaper v-if="route.name === 'home'" />
    <!-- Degraded-mode bar: shows above the routed view on every page when an
         error/critical health issue is active (HEALTH.md # Display). It is in
         the flow above the area the top bar floats over, so the two never
         cover each other. -->
    <HealthBanner />
    <div class="relative flex min-h-0 flex-1 flex-col">
      <!-- On the beige pages the background fades in behind the bar, so content
           that scrolls under it does not collide with the controls. -->
      <div
        v-if="route.name !== 'home'"
        class="pointer-events-none absolute top-0 right-4 left-0 z-20 h-24 bg-linear-to-b from-background from-55% to-transparent max-sm:h-20"
        aria-hidden="true"
      ></div>
      <TopBar />
      <!-- The content wrapper is min-h-full (fills the viewport when short, grows
           with content when long) rather than a fixed h-full box, which would let
           tall pages overflow past the space under them. flex-col so a
           full-height section (Settings' logs pane) can still flex-1 to fill.
           `main` itself must be flex/flex-col (not just a flex *item* of the
           shell) so the wrapper below is a genuine flex item of it: only then
           does the wrapper's resolved height count as "definite" for
           percentage/flex-basis resolution in its descendants. Without this,
           min-h-full's floor only behaves like a real height while content is
           shorter than the viewport; once content (e.g. an expanded Settings
           logs pane) is taller, the whole h-full/flex-1 chain below stops being
           clamped and grows unbounded instead of scrolling internally. w-full on
           the wrapper restores full-width sizing under mx-auto, since a flex
           item with auto margins on the cross axis opts out of the default
           stretch sizing. -->
      <main class="relative flex min-h-0 flex-1 flex-col overflow-y-auto px-4 pt-20 sm:px-6 sm:pt-24">
        <div class="mx-auto flex min-h-full w-full max-w-[1248px] flex-1 flex-col">
          <RouterView v-if="ready" />
          <!-- Space under the last row. This MUST be a real flex child, not
               padding on the wrapper: a flex + overflow-y-auto scroll container
               drops trailing padding-bottom from its scrollable height (verified
               in Chrome). A shrink-0 spacer is counted in scrollHeight. -->
          <div class="h-6 shrink-0" aria-hidden="true"></div>
        </div>
      </main>
    </div>
    <ToastHost />
    <ElevateDialog />
    <!-- Asks the owner about app updates that want more access, once per
         session (UPDATES.md # 6, #633). -->
    <UpdatePrompt />
    <!-- "3 apps updated overnight", once (UPDATES.md # 6, #634). -->
    <UpdatesToast />
  </div>
</template>
