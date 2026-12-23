<script setup lang="ts">
// Per-tile quick menu (DASHBOARD.md # Tile). A small popup opened from the menu
// button beside an app name on the home launcher — a lighter-weight surface than
// the full Settings → Installed apps detail page. It shows the app's logo, name,
// and short description, then two full-width actions:
//   - the service control (Stop running / Start stopped / Retry failed), the same
//     transaction the tile and the detail page run; and
//   - a link to the app's settings page (/settings/apps/<id>).
// Only ever opened for a viewer who may control the app (AppTile gates the button
// to controllers), but the brain re-checks on every mutation regardless.
//
// short_description isn't on the instance — it lives in the catalog, so we fetch
// it lazily here (best-effort, like InstalledAppDetailSection): a Door-2 custom
// app legitimately 404s, leaving just the logo + name with no description.
import { computed } from "vue";
import { RouterLink } from "vue-router";
import { useQuery, useMutation, useQueryClient } from "@tanstack/vue-query";
import { Settings } from "lucide-vue-next";
import { api, waitForJob, type Instance, type CatalogDetail, type Job } from "../api";
import AppIcon from "@/components/ui/AppIcon.vue";
import Button from "@/components/ui/Button.vue";
import Dialog from "@/components/ui/Dialog.vue";

const props = defineProps<{ instance: Instance }>();
const emit = defineEmits<{ close: [] }>();

const qc = useQueryClient();

const running = computed(() => props.instance.state === "running");
const stopped = computed(() => props.instance.state === "stopped");
// `failed` shares the Start control as a click-to-retry (#154): the brain runs
// the identical Start transaction from `stopped` or `failed`.
// An update whose rollback did not bring the old version back (update_failed,
// #631) is retried the same way.
const failed = computed(() => props.instance.state === "failed" || props.instance.state === "update_failed");

// Catalog lookup for the short description. Best-effort: no retry (a Door-2 app
// legitimately 404s) and any failure just leaves the logo + name with no blurb.
const catalogQuery = useQuery({
  queryKey: computed(() => ["catalog", props.instance.manifest_id]),
  queryFn: () => api.get<CatalogDetail>(`/catalog/${props.instance.manifest_id}`),
  enabled: computed(() => !!props.instance.manifest_id),
  retry: false,
});
const shortDescription = computed(() => catalogQuery.data.value?.short_description ?? "");

function invalidate() {
  qc.invalidateQueries({ queryKey: ["apps"] });
  qc.invalidateQueries({ queryKey: ["apps", props.instance.id] });
}

// awaitJob polls to terminal and throws on a failed job, so a job-level failure
// (e.g. compose up never goes healthy) surfaces via useMutation's isError.
async function awaitJob(job: Job): Promise<Job> {
  const done = await waitForJob(job.job_id);
  if (done.status === "failed") throw new Error(done.error?.message || "the operation failed");
  return done;
}

const stop = useMutation({
  mutationFn: async () => awaitJob(await api.post<Job>(`/apps/${props.instance.id}/stop`)),
  onSettled: invalidate,
});
const start = useMutation({
  mutationFn: async () => awaitJob(await api.post<Job>(`/apps/${props.instance.id}/start`)),
  onSettled: invalidate,
});
const busy = computed(() => stop.isPending.value || start.isPending.value);
</script>

<template>
  <Teleport to="body">
    <!-- Esc, the X and a click outside all close it. -->
    <Dialog open closable dismiss-on-backdrop class="max-w-sm" @dismiss="emit('close')">
      <template #header>
        <div class="flex items-start gap-4">
          <AppIcon :url="instance.icon_url" :glyph="instance.icon_glyph" :name="instance.name" class="size-14" />
          <div class="min-w-0 flex-1">
            <h2 class="truncate text-[1.375rem]/7 font-bold">{{ instance.name }}</h2>
            <p v-if="shortDescription" class="mt-0.5 text-sm text-muted-foreground">
              {{ shortDescription }}
            </p>
          </div>
        </div>
      </template>

      <!-- Full-width actions: service control + settings link -->
      <div class="space-y-2">
        <Button
          v-if="running"
          type="button"
          variant="secondary"
          class="w-full"
          :disabled="busy"
          @click="stop.mutate()"
        >
          {{ stop.isPending.value ? "Stopping…" : "Stop service" }}
        </Button>
        <Button v-else type="button" variant="secondary" class="w-full" :disabled="busy" @click="start.mutate()">
          <template v-if="failed">{{ start.isPending.value ? "Retrying…" : "Retry" }}</template>
          <template v-else>{{ start.isPending.value ? "Starting…" : "Start service" }}</template>
        </Button>

        <Button
          :as="RouterLink"
          variant="secondary"
          class="w-full"
          :to="`/settings/apps/${instance.id}`"
          @click="emit('close')"
        >
          <Settings class="size-4" />
          App settings
        </Button>
      </div>

      <!-- Action error surface (job failure / 409 / host 5xx). Gated to the
           state where the relevant button is visible so a stale stop error
           doesn't linger after the user successfully starts the app. -->
      <p v-if="running && stop.isError.value" class="text-sm text-destructive">
        Couldn't stop: {{ (stop.error.value as Error)?.message }}
      </p>
      <p v-if="!running && start.isError.value" class="text-sm text-destructive">
        Couldn't start: {{ (start.error.value as Error)?.message }}
      </p>
    </Dialog>
  </Teleport>
</template>
