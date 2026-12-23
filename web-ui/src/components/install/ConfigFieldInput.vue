<script setup lang="ts">
// One user-supplied setup field (APP_MANIFEST.md # D4) on the install setup
// page. Each field is the app's own env var, so the app_env shows as a small
// monospace hint under the help text: a user reading the app's own docs can
// match it (DASHBOARD.md # Install authorization).
//
// The value is always a string, the way
// the brain takes it: a bool travels as "true" or "false".
import { computed } from "vue";
import type { InstallPlanConfigField } from "../../api";
import Field from "@/components/ui/Field.vue";
import Input from "@/components/ui/Input.vue";
import Select from "@/components/ui/Select.vue";
import Switch from "@/components/ui/Switch.vue";

const props = defineProps<{ field: InstallPlanConfigField }>();
const model = defineModel<string>({ required: true });

const id = computed(() => `config-${props.field.app_env}`);
const helpId = computed(() => `${id.value}-help`);
</script>

<template>
  <!-- bool: the label sits left of the switch, so it reads as one line. -->
  <div v-if="field.type === 'bool'" class="flex items-center justify-between gap-4">
    <span class="flex grow flex-col">
      <label :for="id" class="text-sm/6 font-medium text-foreground">{{ field.title }}</label>
      <span :id="helpId" class="text-sm text-muted-foreground">{{ field.description }}</span>
      <span class="mt-0.5 font-mono text-xs text-muted-foreground">Sets {{ field.app_env }}</span>
    </span>
    <Switch
      :id="id"
      :model-value="model === 'true'"
      :aria-describedby="helpId"
      @update:model-value="(on) => (model = on ? 'true' : 'false')"
    />
  </div>

  <Field v-else :id="id">
    <template #label>
      {{ field.title }}<span v-if="field.required" class="text-destructive"> *</span>
    </template>
    <Select v-if="field.type === 'enum'" v-model="model">
      <!-- A required enum with no default starts unset. The disabled
           placeholder keeps what is shown equal to the empty value, so the
           Install gate stays honest until the user picks. -->
      <option v-if="!field.required" value="">None</option>
      <option v-else value="" disabled>Select…</option>
      <option v-for="opt in field.options ?? []" :key="opt" :value="opt">{{ opt }}</option>
    </Select>
    <Input
      v-else
      v-model="model"
      :type="field.secret ? 'password' : 'text'"
      :placeholder="field.secret ? '' : (field.default ?? '')"
      :autocomplete="field.secret ? 'new-password' : 'off'"
    />
    <template #hint>
      <p class="text-sm">{{ field.description }}</p>
      <p class="mt-0.5 font-mono text-xs">Sets {{ field.app_env }}</p>
    </template>
  </Field>
</template>
