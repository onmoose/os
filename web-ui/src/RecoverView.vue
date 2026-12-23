<script setup lang="ts">
// Recovery-code redemption (AUTH.md # Using the recovery code). A public screen,
// reached while logged out from the login screen's "Forgot password?" link —
// App.vue renders it directly when the path is /recover and there's no session.
//
// One form (username + recovery code + new password) maps to the brain's single
// POST /api/v1/recover call. The real code is 24 hex chars (what Setup.vue shows
// at first-run), so the field is plain text — no XXXX-XXXX mask. On success the
// brain resets the password, consumes the old code, and returns a fresh one,
// which we show exactly once before sending the user back to sign in.
import { ref } from "vue";
import { RouterLink, useRouter } from "vue-router";
import { redeemRecoveryCode } from "./auth";
import type { ApiError } from "./api";
import Button from "@/components/ui/Button.vue";
import Heading from "@/components/ui/Heading.vue";
import AuthScreen from "@/components/AuthScreen.vue";
import AuthCard from "@/components/AuthCard.vue";
import Checkbox from "@/components/ui/Checkbox.vue";
import Field from "@/components/ui/Field.vue";
import Input from "@/components/ui/Input.vue";

const router = useRouter();

const username = ref("");
const code = ref("");
const newPassword = ref("");
const submitting = ref(false);
const error = ref("");

// Set once recovery succeeds — flips the view to the show-once code screen.
const newCode = ref<string | null>(null);
const saved = ref(false);
const copied = ref(false);

async function submit() {
  error.value = "";
  submitting.value = true;
  try {
    newCode.value = await redeemRecoveryCode(username.value.trim(), code.value.trim(), newPassword.value);
  } catch (e) {
    // 401 covers both an unknown username and a wrong code — stay generic so we
    // never confirm whether the username exists. Surface anything else (e.g. a
    // 502 if host-agent is unreachable) so the user knows to retry.
    const ae = e as ApiError;
    error.value = ae.status === 401 ? "Recovery code incorrect." : ae.message || "Recovery failed.";
  } finally {
    submitting.value = false;
  }
}

async function copyCode() {
  if (!newCode.value) return;
  try {
    await navigator.clipboard.writeText(newCode.value);
    copied.value = true;
  } catch {
    // Clipboard can be unavailable on an insecure context (.local is HTTP-only);
    // the code is on screen to copy by hand.
  }
}

function done() {
  // Recovery terminates at the login screen — the user signs in with the new
  // password. While logged out, "/" renders Login (App.vue's auth gate).
  router.push("/");
}
</script>

<template>
  <AuthScreen>
    <!-- Phase 1: redeem the recovery code -->
    <AuthCard v-if="!newCode" as="form" @submit.prevent="submit">
      <Heading :level="3" as="h2">Recover your account</Heading>
      <p class="text-sm text-muted-foreground">Enter your recovery code to set a new password.</p>
      <Field label="Username">
        <Input v-model="username" autocomplete="username" required autofocus />
      </Field>
      <Field label="Recovery code">
        <Input v-model="code" autocomplete="off" spellcheck="false" required />
      </Field>
      <Field label="New password">
        <Input v-model="newPassword" type="password" autocomplete="new-password" required />
      </Field>
      <Button type="submit" :disabled="submitting" size="lg" class="mt-2">
        {{ submitting ? "Resetting…" : "Reset password" }}
      </Button>
      <p v-if="error" class="text-sm text-destructive" role="alert">{{ error }}</p>
      <Button :as="RouterLink" to="/" variant="ghost" size="sm" class="self-center text-muted-foreground">← Back to sign in</Button>
    </AuthCard>

    <!-- Phase 2: show the fresh recovery code exactly once -->
    <AuthCard v-else as="form" @submit.prevent="done">
      <Heading :level="3" as="h2">Save your new recovery code</Heading>
      <p class="text-sm text-muted-foreground">
        Your password is reset. Write this new code down — your old one no longer works, and we
        don't store the code itself, just a hash.
      </p>
      <div class="rounded-xl bg-muted p-3 font-mono text-[0.9375rem] break-all">{{ newCode }}</div>
      <Button type="button" variant="secondary" size="sm" class="self-start" @click="copyCode">
        {{ copied ? "Copied" : "Copy" }}
      </Button>
      <label class="flex min-h-8 cursor-pointer items-center gap-2.5 text-sm font-medium text-foreground">
        <Checkbox v-model="saved" />
        I've saved this recovery code
      </label>
      <Button type="submit" :disabled="!saved" size="lg" class="mt-2">Continue to sign in</Button>
    </AuthCard>
  </AuthScreen>
</template>
