<script setup lang="ts">
// The small panel shown when someone picks Antler on a hosted box that is billed
// and has no plan yet. Antler is offered as a link: the owner gets a button that
// opens the plan page in a new tab, and any other user is told to ask the box's
// owner. Nothing is sold here, and the account does not exist until the plan
// does.
//
// While the panel is open it asks the box every five seconds, and again when the
// tab gets focus back (the owner comes back from the plan page). The box reads
// the plan from the control plane on that ask, at most once in a few seconds, and
// makes the account when it finds one. The panel then says "ready" and its
// parent carries on with the account, as if it had been there all along.
import { ref, watch } from "vue";
import { useQuery, useQueryClient } from "@tanstack/vue-query";
import { ExternalLink } from "lucide-vue-next";
import { api, type MooseAI } from "../api";
import { isBoxOwner } from "../auth";
import { MOOSE_AI_KEY } from "../useAntler";
import Button from "./ui/Button.vue";

const emit = defineEmits<{ ready: [] }>();
const qc = useQueryClient();

const poll = useQuery({
  queryKey: [...MOOSE_AI_KEY, "poll"],
  queryFn: () => api.get<MooseAI>("/ai-services/moose?refresh=true"),
  refetchInterval: 5000,
  refetchOnWindowFocus: "always",
  staleTime: 0,
  gcTime: 0,
});

let done = false;
watch(
  () => poll.data.value,
  async (d) => {
    if (done || !d || !d.offered || d.needs_plan) return;
    done = true;
    // The shared answer and the account list are read again before the parent
    // acts, so it finds the account.
    await Promise.all([
      qc.invalidateQueries({ queryKey: MOOSE_AI_KEY, exact: true }),
      qc.invalidateQueries({ queryKey: ["ai-accounts"] }),
    ]);
    emit("ready");
  },
);

const owner = isBoxOwner();
const link = () => poll.data.value?.get_antler_url ?? "";
const opened = ref(false);
</script>

<template>
  <div class="space-y-3 rounded-lg border border-border bg-card p-4" data-testid="antler-panel">
    <p class="text-sm text-foreground">Antler needs a plan on this box.</p>
    <template v-if="owner">
      <p v-if="!link()" class="text-sm text-muted-foreground">The plan page is not available right now.</p>
      <Button v-else as="a" size="sm" :href="link()" target="_blank" rel="noopener noreferrer" @click="opened = true">
        Get Antler <ExternalLink class="size-3.5" aria-hidden="true" />
      </Button>
    </template>
    <p v-else class="text-sm text-muted-foreground">Ask the owner of this box to get an Antler plan.</p>
    <p class="text-xs text-muted-foreground" role="status">
      {{ opened ? "Waiting for the plan. This page picks it up by itself." : "This page picks up a plan by itself." }}
    </p>
  </div>
</template>
