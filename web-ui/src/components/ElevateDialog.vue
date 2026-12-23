<script setup lang="ts">
// Password re-prompt for elevation (USERS_AND_GROUPS.md # Elevation in the UI).
// The sudo-in-UI pattern: a destructive admin op asks for the password once,
// then the brain's 5-minute window covers the rest. Mounted once in AppShell;
// driven entirely by elevate.ts singleton state.
import { ref, watch, nextTick, useId } from "vue";
import {
  elevateVisible,
  elevateSubmitting,
  elevateError,
  submitElevation,
  cancelElevation,
} from "../elevate";
import Button from "@/components/ui/Button.vue";
import Dialog from "@/components/ui/Dialog.vue";
import Field from "@/components/ui/Field.vue";
import Input from "@/components/ui/Input.vue";

const password = ref("");
const input = ref<InstanceType<typeof Input> | null>(null);
const formId = useId();

// Clear the field on each open and focus it.
watch(elevateVisible, async (open) => {
  if (open) {
    password.value = "";
    await nextTick();
    input.value?.focus();
  }
});

function submit() {
  submitElevation(password.value);
}

// A click outside cancels. Esc does nothing here.
function onDismiss(reason: string) {
  if (reason === "backdrop") cancelElevation();
}
</script>

<template>
  <Dialog
    v-if="elevateVisible"
    open
    title="Confirm it's you"
    class="max-w-sm"
    dismiss-on-backdrop
    @dismiss="onDismiss"
  >
    <form :id="formId" class="space-y-4" @submit.prevent="submit">
      <p class="text-[0.9375rem] text-muted-foreground">
        Re-enter your password to make admin changes. We'll remember it for a few minutes.
      </p>
      <Field :error="elevateError || undefined">
        <Input
          ref="input"
          v-model="password"
          type="password"
          placeholder="Password"
          aria-label="Password"
          autocomplete="current-password"
        />
      </Field>
    </form>
    <template #footer>
      <Button type="button" variant="secondary" @click="cancelElevation">Cancel</Button>
      <Button type="submit" :form="formId" :disabled="elevateSubmitting || !password">
        {{ elevateSubmitting ? "Confirming…" : "Confirm" }}
      </Button>
    </template>
  </Dialog>
</template>
