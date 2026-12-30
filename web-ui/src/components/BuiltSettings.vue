<script setup lang="ts">
// The settings of an app moose builds (APP_HOSTING.md # Settings): what its owner
// filled in, to change, remove or add to. A change reaches the app with its next
// publish. What moose sets itself is not here, and a secret is never shown.
import { computed, ref } from "vue";
import { useMutation, useQuery, useQueryClient } from "@tanstack/vue-query";
import { api, type BuiltSettings } from "@/api";
import Button from "@/components/ui/Button.vue";
import Card from "@/components/ui/Card.vue";
import Checkbox from "@/components/ui/Checkbox.vue";
import Field from "@/components/ui/Field.vue";
import Heading from "@/components/ui/Heading.vue";
import Input from "@/components/ui/Input.vue";

const props = defineProps<{ id: string }>();
const qc = useQueryClient();
const key = computed(() => ["apps", props.id, "settings"]);
const query = useQuery({ queryKey: key, queryFn: () => api.get<BuiltSettings>(`/apps/${props.id}/settings`) });
const settings = computed(() => query.data.value?.settings ?? []);

// The one form that is open: a setting's name, "" for a new one, null for none.
const editing = ref<string | null>(null);
const name = ref("");
const value = ref("");
const secret = ref(true);

const save = useMutation({
  mutationFn: (change: { set?: { name: string; value: string; secret: boolean }[]; remove?: string[] }) =>
    api.put<BuiltSettings>(`/apps/${props.id}/settings`, change),
  onSuccess: (data, change) => {
    qc.setQueryData(key.value, data);
    // Removing one leaves a form that is open for another.
    if (change.set) editing.value = null;
  },
});

function open(s?: { name: string; value?: string; secret: boolean }) {
  save.reset();
  editing.value = s?.name ?? "";
  name.value = s?.name ?? "";
  value.value = s?.value ?? "";
  secret.value = s?.secret ?? true;
}
function submit() {
  save.mutate({ set: [{ name: name.value, value: value.value, secret: secret.value }] });
}
</script>

<template>
  <section class="space-y-3">
    <div class="space-y-1">
      <Heading :level="3" as="h2">Settings</Heading>
      <p class="text-xs text-muted-foreground">Changes take effect the next time you publish.</p>
    </div>
    <p v-if="query.isLoading.value" class="text-sm text-muted-foreground">Loading…</p>
    <p v-else-if="query.isError.value" class="text-sm text-destructive">Couldn't load this. {{ query.error.value!.message }}</p>
    <template v-else>
      <Card v-if="settings.length || editing === ''" class="divide-y divide-border">
        <div v-for="s in settings" :key="s.name" class="px-5 py-3.5">
          <form v-if="editing === s.name" class="space-y-4" @submit.prevent="submit">
            <Field :label="s.name">
              <Input v-model="value" :type="s.secret ? 'password' : 'text'" autocomplete="off" required />
            </Field>
            <div class="flex gap-2">
              <Button type="submit" size="sm" :disabled="!value || save.isPending.value">{{ save.isPending.value ? "Saving…" : "Save" }}</Button>
              <Button type="button" size="sm" variant="ghost" @click="editing = null">Cancel</Button>
            </div>
          </form>
          <div v-else class="flex flex-wrap items-center gap-3">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-medium wrap-anywhere">{{ s.name }}</div>
              <div class="text-xs wrap-anywhere text-muted-foreground">{{ s.secret ? "Set" : s.value }}</div>
            </div>
            <Button size="sm" variant="secondary" @click="open(s)">{{ s.secret ? "Replace" : "Change" }}</Button>
            <Button size="sm" variant="ghost" :disabled="save.isPending.value" @click="save.mutate({ remove: [s.name] })">Remove</Button>
          </div>
        </div>
        <form v-if="editing === ''" class="space-y-4 px-5 py-4" @submit.prevent="submit">
          <Field label="Name">
            <Input v-model.trim="name" autocapitalize="characters" autocomplete="off" spellcheck="false" required />
          </Field>
          <Field label="Value">
            <Input v-model="value" :type="secret ? 'password' : 'text'" autocomplete="off" required />
          </Field>
          <label class="flex items-center gap-2 text-sm">
            <Checkbox v-model="secret" />
            Hide the value
          </label>
          <div class="flex gap-2">
            <Button type="submit" size="sm" :disabled="!name || !value || save.isPending.value">{{ save.isPending.value ? "Saving…" : "Save" }}</Button>
            <Button type="button" size="sm" variant="ghost" @click="editing = null">Cancel</Button>
          </div>
        </form>
      </Card>
      <p v-if="save.isError.value" class="text-sm text-destructive" role="alert">{{ save.error.value!.message }}</p>
      <Button v-if="editing !== ''" size="sm" variant="secondary" @click="open()">Add a setting</Button>
    </template>
  </section>
</template>
