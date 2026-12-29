<script setup lang="ts">
// Settings > Installed apps > Custom app (DASHBOARD.md # Where it lives). On a
// box that can build its owner's own apps (#727) it first asks what to add: a
// folder, or a compose file. After a folder comes one page with the app's address
// and Publish; then moose makes the app, and its page shows the build. On every
// other box it goes straight to the compose form, as before.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { useMutation, useQueryClient } from "@tanstack/vue-query";
import { FileCode, Folder } from "lucide-vue-next";
import { ApiError, api, type Address, type Instance } from "@/api";
import { useAuth } from "@/auth";
import FolderChooser from "@/components/install/FolderChooser.vue";
import BackLink from "@/components/ui/BackLink.vue";
import Button from "@/components/ui/Button.vue";
import Card from "@/components/ui/Card.vue";
import { choiceClass } from "@/components/ui/choice";
import Field from "@/components/ui/Field.vue";
import Heading from "@/components/ui/Heading.vue";
import Input from "@/components/ui/Input.vue";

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

// The folder that was picked, and the address the app will have. The box cleans
// what is typed and says whether it is free, each time the field is left.
const folder = ref("");
const slug = ref("");
const checked = ref<Address | null>(null);
const check = useMutation({
  mutationFn: (name: string) => api.get<Address>(`/apps/address?name=${encodeURIComponent(name)}`),
});
const domain = ref("");
let asked = 0;
async function look(name: string, take = false) {
  make.reset();
  const mine = ++asked;
  try {
    let a = await check.mutateAsync(name);
    if (mine !== asked) return; // a newer check, or another folder
    domain.value = a.domain;
    // The name moose starts with is one that can be had.
    if (take && !a.free && a.suggestion) a = { ...a, slug: a.suggestion, free: true, reason: undefined };
    if (slug.value !== (take ? "" : name)) return; // typed on since
    checked.value = a;
    slug.value = a.slug;
  } catch {
    // check.error says it.
  }
}
function pick(path: string) {
  folder.value = path;
  checked.value = null;
  slug.value = "";
  void look(path.split("/").pop() ?? "", true);
}
function leave() {
  if (slug.value !== checked.value?.slug || !checked.value.free) void look(slug.value);
}

const make = useMutation({
  mutationFn: () => api.post<Instance>("/apps/from-folder", { folder: folder.value, slug: slug.value }),
  onSuccess: (app) => {
    qc.invalidateQueries({ queryKey: ["apps"] });
    router.push(`/settings/apps/${app.id}`);
  },
});
const ready = computed(() => !!checked.value?.free && checked.value.slug === slug.value && !check.isPending.value);
// A click on Publish leaves the field first, so it waits for that check.
async function publish() {
  if (!ready.value) await look(slug.value);
  if (ready.value && !make.isPending.value) make.mutate();
}
// The address can be taken between the check and Publish.
const refused = computed(() => make.error.value instanceof ApiError && make.error.value.status === 409);
const addressError = computed(() => {
  if (refused.value) return make.error.value!.message;
  if (check.isError.value) return `Couldn't check the address. ${check.error.value!.message}`;
  return checked.value && !checked.value.free && checked.value.slug === slug.value ? checked.value.reason : undefined;
});
const intro = computed(() => {
  if (folder.value) return `Choose the address of the app in ${folder.value}. Only you can open it.`;
  return choosing.value ? "Choose the folder of the app. It needs a Dockerfile." : "What do you want to add?";
});
</script>

<template>
  <div v-if="currentUser?.app_hosting" class="mx-auto max-w-2xl space-y-6">
    <BackLink to="/settings/apps">Installed apps</BackLink>
    <div class="space-y-2">
      <Heading>Custom app</Heading>
      <p class="text-sm text-muted-foreground">
        {{ intro }}
      </p>
    </div>

    <Card v-if="folder" as="form" class="space-y-5 p-5" @submit.prevent="publish">
      <Field label="Address" :error="addressError" :hint="ready && !addressError ? 'This address is available.' : undefined">
        <div class="flex flex-wrap items-center gap-2">
          <Input
            v-model.trim="slug"
            class="w-56 max-w-full"
            maxlength="40"
            autocapitalize="none"
            autocomplete="off"
            spellcheck="false"
            required
            @blur="leave"
          />
          <span class="text-sm wrap-anywhere text-muted-foreground">{{ domain }}</span>
        </div>
      </Field>
      <p v-if="make.isError.value && !refused" class="text-sm text-destructive" role="alert">{{ (make.error.value as Error).message }}</p>
      <div class="flex justify-end gap-2">
        <Button type="button" variant="ghost" :disabled="make.isPending.value" @click="folder = ''">Back</Button>
        <Button type="submit" :disabled="!slug || !!addressError || make.isPending.value">{{ make.isPending.value ? "Publishing…" : "Publish" }}</Button>
      </div>
    </Card>
    <FolderChooser
      v-else-if="choosing"
      existing-only
      :sources="['personal']"
      source="personal"
      start="Projects"
      :start-new="false"
      @choose="(p) => pick(p.path)"
      @cancel="choosing = false"
    />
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
