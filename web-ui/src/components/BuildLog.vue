<script setup lang="ts">
// The build log of an app moose builds (#727): a closed row next to Logs at the
// bottom of the app page, because it is technical. It opens by itself only when
// the last publish failed. The stream is open only while the row is.
import { computed, nextTick, ref, watch } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { ChevronDown } from "lucide-vue-next";
import { api, type BuiltApp } from "@/api";
import { shownDeploy } from "@/deploys";
import { useDeployLog } from "@/useDeployLog";

const props = defineProps<{ id: string }>();
const query = useQuery({
  queryKey: computed(() => ["apps", props.id, "deploys"]),
  queryFn: () => api.get<BuiltApp>(`/apps/${props.id}/deploys`),
});
const deploy = computed(() => shownDeploy(query.data.value?.deploys ?? []));

const open = ref(false);
watch(
  () => (deploy.value?.state === "failed" ? deploy.value.number : 0),
  (failed) => (open.value = failed > 0),
  { immediate: true },
);

const { text: log } = useDeployLog(
  computed(() => props.id),
  computed(() => (open.value ? (deploy.value?.number ?? null) : null)),
);
const box = ref<HTMLElement | null>(null);
watch(log, async () => {
  const el = box.value;
  if (!el || el.scrollHeight - el.scrollTop - el.clientHeight > 40) return;
  await nextTick();
  el.scrollTop = el.scrollHeight;
});
</script>

<template>
  <section v-if="deploy" class="flex flex-col gap-2">
    <button
      type="button"
      class="flex w-full shrink-0 cursor-pointer items-center justify-between gap-3 rounded-xl bg-card px-5 py-4 text-sm hover:bg-panel focus-visible:outline-2 focus-visible:outline-selection"
      :aria-expanded="open"
      @click="open = !open"
    >
      <span class="font-medium">Build log</span>
      <ChevronDown class="size-4 shrink-0 text-muted-foreground transition-transform" :class="{ 'rotate-180': open }" />
    </button>
    <pre
      v-if="open"
      ref="box"
      class="max-h-96 overflow-auto rounded-xl bg-card px-4 py-3 font-mono text-[0.75rem] leading-relaxed whitespace-pre-wrap wrap-anywhere"
    >{{ log || "Nothing in the log yet." }}</pre>
  </section>
</template>
