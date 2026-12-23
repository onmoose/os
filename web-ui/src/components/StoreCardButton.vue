<script setup lang="ts">
// The small button on a Store card or row: Open for an app the user can open,
// else Get, which runs the app's normal install flow (useStartInstall), the
// same as Install on the app page. An app this box cannot install opens its
// app page, which says why.
//
// It shows while the pointer is on the card, on keyboard focus, and for as long
// as an install runs. The parent is a `group` and sets the place. The button
// sits beside the card's link, not in it, because a link cannot hold another
// control. While hidden it takes no taps, so on a touch screen a tap opens the
// app page, which has the same buttons.
import { computed, onUnmounted, ref, toRef } from "vue";
import { useRouter } from "vue-router";
import type { CatalogEntry } from "../api";
import { useAppInstances, useStartInstall } from "../useInstall";
import HealthGated from "./HealthGated.vue";
import Button from "@/components/ui/Button.vue";

const props = defineProps<{ app: CatalogEntry }>();
const router = useRouter();
const manifestId = toRef(() => props.app.id);

const { installing, openInstance } = useAppInstances(manifestId);

// The Store lists every app, so the install plan is read on the press, not for
// each card. It is read again on every press: an old one can miss a warning.
const { planQuery, goInstall, pending } = useStartInstall(manifestId, { fromList: true });
const reading = ref(false);
let gone = false;
onUnmounted(() => (gone = true));
async function get() {
  if (busy.value) return;
  reading.value = true;
  const { data, isError } = await planQuery.refetch();
  reading.value = false;
  if (gone) return;
  const page = `/store/${encodeURIComponent(props.app.id)}`;
  // The install pages show a failed plan, with a retry.
  if (isError || !data) router.push(`${page}/install`);
  else if (data.unavailable) router.push(page);
  else goInstall(data);
}

const busy = computed(() => installing.value || reading.value || pending.value);
const look = "min-w-16 bg-card font-bold hover:bg-tag";
</script>

<template>
  <div
    :data-busy="busy ? '' : undefined"
    class="absolute transition-opacity duration-150"
    :class="
      busy
        ? ''
        : 'pointer-events-none opacity-0 group-hover:pointer-events-auto group-hover:opacity-100 group-has-focus-visible:pointer-events-auto group-has-focus-visible:opacity-100'
    "
  >
    <Button
      v-if="openInstance"
      as="a"
      variant="secondary"
      size="sm"
      :href="openInstance.url"
      target="_blank"
      rel="noopener"
      :aria-label="`Open ${app.name}`"
      :class="look"
    >
      Open
    </Button>
    <HealthGated v-else blocks="apps">
      <Button
        variant="secondary"
        size="sm"
        :disabled="busy"
        :aria-label="busy ? undefined : `Get ${app.name}`"
        :class="look"
        @click="get"
      >
        {{ installing ? "Installing…" : busy ? "Starting…" : "Get" }}
      </Button>
    </HealthGated>
  </div>
</template>
