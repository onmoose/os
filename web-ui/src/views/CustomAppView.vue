<script setup lang="ts">
// Settings > Installed apps > Custom app (DASHBOARD.md # Where it lives). On a
// box that can build its owner's own apps (#727) it first asks what to add: a
// folder, or a compose file. Picking a folder is the whole form: moose makes the
// app, and its page shows the build. On every other box it goes straight to the
// compose form, as before.
import { ref, watch } from "vue";
import { useRouter } from "vue-router";
import { useMutation, useQueryClient } from "@tanstack/vue-query";
import { FileCode, Folder } from "lucide-vue-next";
import { api, type Instance } from "@/api";
import { useAuth } from "@/auth";
import FolderChooser from "@/components/install/FolderChooser.vue";
import BackLink from "@/components/ui/BackLink.vue";
import { choiceClass } from "@/components/ui/choice";
import Heading from "@/components/ui/Heading.vue";

const COMPOSE = "/store/custom/compose";
const router = useRouter();
const qc = useQueryClient();
const { currentUser } = useAuth();

watch(
  currentUser,
  (u) => {
    if (!u) return;
    if (u.role !== "admin") router.replace("/settings/apps");
    else if (!u.app_hosting) router.replace(COMPOSE);
  },
  { immediate: true },
);

const choosing = ref(false);
const make = useMutation({
  mutationFn: (folder: string) => api.post<Instance>("/apps/from-folder", { folder }),
  onSuccess: (app) => {
    qc.invalidateQueries({ queryKey: ["apps"] });
    router.push(`/settings/apps/${app.id}`);
  },
});
</script>

<template>
  <div v-if="currentUser?.app_hosting" class="mx-auto max-w-2xl space-y-6">
    <BackLink to="/settings/apps">Installed apps</BackLink>
    <div class="space-y-2">
      <Heading>Custom app</Heading>
      <p class="text-sm text-muted-foreground">
        {{ choosing ? "Choose the folder of the app. It needs a Dockerfile. moose builds it and publishes it at once, and only you can open it." : "What do you want to add?" }}
      </p>
    </div>

    <template v-if="choosing">
      <p v-if="make.isPending.value" class="text-sm text-muted-foreground">Making the app…</p>
      <FolderChooser
        v-else
        existing-only
        :sources="['personal']"
        source="personal"
        start="Projects"
        :start-new="false"
        @choose="(pick) => make.mutate(pick.path)"
        @cancel="choosing = false"
      />
      <p v-if="make.isError.value" class="text-sm text-destructive" role="alert">{{ (make.error.value as Error).message }}</p>
    </template>
    <div v-else class="space-y-3">
      <button type="button" :class="choiceClass" @click="choosing = true">
        <Folder class="size-5 shrink-0" aria-hidden="true" />
        <span class="min-w-0 flex-1">
          <span class="block text-sm font-medium">A folder</span>
          <span class="block text-xs text-muted-foreground">An app you or your agent wrote on this box, with a Dockerfile.</span>
        </span>
      </button>
      <button type="button" :class="choiceClass" @click="router.push(COMPOSE)">
        <FileCode class="size-5 shrink-0" aria-hidden="true" />
        <span class="min-w-0 flex-1">
          <span class="block text-sm font-medium">A compose file</span>
          <span class="block text-xs text-muted-foreground">A ready-made app from its docker-compose.yml.</span>
        </span>
      </button>
    </div>
  </div>
</template>
