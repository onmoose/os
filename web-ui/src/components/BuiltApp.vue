<script setup lang="ts">
// The part of an app's settings page for an app moose builds from the owner's
// folder (#727, APP_HOSTING.md # The dashboard). It takes the place of Updates:
// the version, Publish again, the deploy that runs now with Cancel, why the last one failed, and the way back to the earlier version.
import { computed, ref, watch } from "vue";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { ApiError, api, type AtRisk, type BuiltApp, type Deploy, type Instance } from "@/api";
import { agentPrompt, canPrompt, currentDeploy, deployStep } from "@/deploys";
import { useDeployLog } from "@/useDeployLog";
import RollbackButton from "@/components/RollbackButton.vue";
import Button from "@/components/ui/Button.vue";
import Card from "@/components/ui/Card.vue";
import Field from "@/components/ui/Field.vue";
import Heading from "@/components/ui/Heading.vue";
import Input from "@/components/ui/Input.vue";
import Notice from "@/components/ui/Notice.vue";
import Spinner from "@/components/ui/Spinner.vue";

const props = defineProps<{ app: Instance }>();
const qc = useQueryClient();
const id = computed(() => props.app.id);

// The key is under ["apps"], so every app and deploy event reads it again.
const query = useQuery({
  queryKey: computed(() => ["apps", id.value, "deploys"]),
  queryFn: () => api.get<BuiltApp>(`/apps/${id.value}/deploys`),
});
const built = computed(() => query.data.value ?? null);

// Folders the next publish would lose. It has a key of its own, because the
// answer can take seconds and must not be asked for again at every app event.
const atRisk = useQuery({
  queryKey: computed(() => ["app-at-risk", id.value, props.app.version]),
  queryFn: () => api.get<AtRisk>(`/apps/${id.value}/at-risk`),
  enabled: computed(() => !props.app.unpublished),
});
const lost = computed(() => new Intl.ListFormat("en").format(atRisk.data.value?.folders ?? []));
const deploys = computed<Deploy[]>(() => built.value?.deploys ?? []);
const latest = computed<Deploy | null>(() => deploys.value[0] ?? null);
const current = computed(() => currentDeploy(deploys.value));

const port = ref<string | number>("");
// Also when the app is silent on the port the owner gave: that one can be wrong.
const askPort = computed(() => {
  if (latest.value?.state !== "failed") return false;
  return latest.value.failed_kind === "port" || (latest.value.failed_kind === "no_answer" && !!built.value?.port);
});
watch(
  () => (askPort.value ? latest.value?.number : null),
  () => (port.value = askPort.value ? built.value?.port || "" : ""),
  { immediate: true },
);

const refresh = () => qc.invalidateQueries({ queryKey: ["apps"] });
const publish = useMutation({
  mutationFn: () => api.post<Deploy>(`/apps/${id.value}/deploys`, port.value ? { port: Number(port.value) } : {}),
  onSuccess: () => {
    port.value = "";
  },
  onSettled: refresh,
});
const cancel = useMutation({
  mutationFn: (n: number) => api.post(`/apps/${id.value}/deploys/${n}/cancel`),
  onSettled: refresh,
});
const message = (e: unknown) => (e instanceof ApiError || e instanceof Error ? e.message : "Something went wrong");

// The end of the log goes into the prompt, so it is read only when there is one
// to copy. The log itself is at the bottom of the page (BuildLog).
const { text: log } = useDeployLog(
  id,
  computed(() => (latest.value && canPrompt(latest.value) ? latest.value.number : null)),
);

const copied = ref(false);
async function copyPrompt() {
  if (!built.value || !latest.value) return;
  await navigator.clipboard.writeText(agentPrompt(built.value.folder, latest.value, log.value));
  copied.value = true;
  setTimeout(() => (copied.value = false), 2000);
}
</script>

<template>
  <section class="space-y-2">
    <Heading :level="3" as="h2">Publishing</Heading>
    <p v-if="query.isLoading.value" class="text-sm text-muted-foreground">Loading…</p>
    <p v-else-if="query.isError.value" class="text-sm text-destructive">Couldn't load this. {{ message(query.error.value) }}</p>
    <template v-else-if="built">
      <Notice v-if="lost" tone="warning" title="Some data in this app will be lost when you publish again" class="wrap-anywhere">
        The app saves files in {{ lost }}, which moose doesn't keep. Save them in /moose/data instead.
      </Notice>
      <Card class="divide-y divide-border">
        <div class="flex flex-wrap items-center gap-3 px-5 py-4">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">{{ app.unpublished ? "Not published yet" : `Version ${app.version}` }}</div>
            <div class="text-xs wrap-anywhere text-muted-foreground">
              From {{ built.folder }}. Click Publish again if you've made changes to the project.
            </div>
          </div>
          <Button v-if="!askPort || current" size="sm" :disabled="publish.isPending.value || app.state === 'updating'" @click="publish.mutate()">
            {{ publish.isPending.value ? "Publishing…" : "Publish again" }}
          </Button>
        </div>

        <div v-if="current" class="flex flex-wrap items-center gap-3 px-5 py-4">
          <Spinner class="size-4" />
          <div class="min-w-0 flex-1 text-sm" aria-live="polite">{{ deployStep(current) }}</div>
          <Button
            v-if="current.state !== 'starting'"
            size="sm"
            variant="ghost"
            :disabled="cancel.isPending.value"
            @click="cancel.mutate(current.number)"
          >
            {{ cancel.isPending.value ? "Cancelling…" : "Cancel" }}
          </Button>
        </div>

        <div v-else-if="latest?.state === 'failed'" class="space-y-3 px-5 py-4">
          <Notice tone="error" title="The last publish failed">
            {{ latest.message }}.
            <template v-if="!app.unpublished">Version {{ app.version }} is still the one in use.</template>
          </Notice>
          <form v-if="askPort" class="flex flex-wrap items-end gap-2" @submit.prevent="publish.mutate()">
            <Field label="Port the app listens on" class="w-56">
              <Input v-model="port" type="number" min="1" max="65535" inputmode="numeric" required />
            </Field>
            <Button type="submit" :disabled="!port || publish.isPending.value">
              {{ publish.isPending.value ? "Publishing…" : "Publish again" }}
            </Button>
          </form>
          <Button v-if="canPrompt(latest)" size="sm" variant="secondary" @click="copyPrompt">
            {{ copied ? "Copied" : "Copy a prompt for your agent" }}
          </Button>
        </div>

        <div v-if="app.update.updated_from && !current" class="flex flex-wrap items-center gap-3 px-5 py-4">
          <div class="min-w-0 flex-1 text-xs text-muted-foreground">
            Use this to go back to your previous version.
          </div>
          <RollbackButton v-if="app.update.can_rollback" :app="app" link />
        </div>
      </Card>
      <p v-if="publish.isError.value" class="text-sm text-destructive">Couldn't publish: {{ message(publish.error.value) }}</p>
      <p v-if="cancel.isError.value" class="text-sm text-destructive">Couldn't cancel: {{ message(cancel.error.value) }}</p>
    </template>
  </section>
</template>
