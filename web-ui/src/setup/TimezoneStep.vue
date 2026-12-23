<script setup lang="ts">
// First-run wizard, step 2 — system time zone (FIRST_RUN.md # Step 3, TIME.md).
// FIRST_RUN specs IP-geolocation auto-detect; we default to the browser's
// resolved zone instead — no server-side geolocation dependency, and for a
// hosted box configured "from my own laptop" the operator's browser zone is the
// better signal. The full IANA list is always shown so the default is
// overridable here (not only later in Settings).
import { ref } from "vue";
import { setSystemTimezone } from "../auth";
import type { ApiError } from "../api";
import Button from "@/components/ui/Button.vue";
import Heading from "@/components/ui/Heading.vue";
import AuthCard from "@/components/AuthCard.vue";
import Field from "@/components/ui/Field.vue";
import Select from "@/components/ui/Select.vue";

const emit = defineEmits<{ done: [] }>();

const detected = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
// Intl.supportedValuesOf ships the browser's IANA list — no bundled tz table.
// Guard for engines that predate it (fall back to just the detected zone).
const zones: string[] =
  typeof Intl.supportedValuesOf === "function"
    ? Intl.supportedValuesOf("timeZone")
    : [detected];
const zone = ref(detected);
const submitting = ref(false);
const error = ref("");

async function submit() {
  error.value = "";
  submitting.value = true;
  try {
    await setSystemTimezone(zone.value);
    emit("done");
  } catch (e) {
    error.value = (e as ApiError).message || "Couldn't set the time zone";
  } finally {
    submitting.value = false;
  }
}
</script>

<template>
  <AuthCard as="form" @submit.prevent="submit">
    <Heading :level="3" as="h2">Time zone</Heading>
    <p class="text-sm text-muted-foreground">Used for schedules, logs, and timestamps across the box.</p>
    <Field label="Time zone">
      <Select v-model="zone" required>
        <option v-for="z in zones" :key="z" :value="z">{{ z }}</option>
      </Select>
    </Field>
    <Button type="submit" :disabled="submitting" size="lg" class="mt-2">
      {{ submitting ? "Saving…" : "Continue" }}
    </Button>
    <p v-if="error" class="text-sm text-destructive" role="alert">{{ error }}</p>
  </AuthCard>
</template>
