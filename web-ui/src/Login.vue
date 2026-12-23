<script setup lang="ts">
// Login screen — AUTH.md # Login screen UX: user-list style (macOS / Plex / Synology
// pattern). Users are fetched from GET /auth/users. Click a name → password field
// appears → submit. No username text field.
//
// Appliance-only in practice: on hosted, App.vue bounces an unauthenticated
// visitor to the portal, so this screen never renders and /auth/users answers 404
// there.
import { ref } from "vue";
import { RouterLink } from "vue-router";
import { useQuery } from "@tanstack/vue-query";
import { api, type ApiError } from "./api";
import { login } from "./auth";
import Button from "@/components/ui/Button.vue";
import Heading from "@/components/ui/Heading.vue";
import AuthScreen from "@/components/AuthScreen.vue";
import AuthCard from "@/components/AuthCard.vue";
import { ArrowLeft } from "lucide-vue-next";
import Field from "@/components/ui/Field.vue";
import Input from "@/components/ui/Input.vue";

// username is the account name POST /login authenticates on; display_name is
// what the person is called and the only one this screen shows
// (FIRST_RUN.md # Identity & display names).
interface PickerUser { id: string; username: string; display_name: string; }

// Public endpoint on the appliance: lists users for the login picker (no session
// required). 404 on hosted, where this screen is never reached.
const users = useQuery({
  queryKey: ["auth-users"],
  queryFn: () => api.get<{ users: PickerUser[] }>("/auth/users"),
});

const selected = ref<PickerUser | null>(null);
const password = ref("");
const submitting = ref(false);
const error = ref("");

function pick(u: PickerUser) {
  selected.value = u;
  password.value = "";
  error.value = "";
}

function back() {
  selected.value = null;
  password.value = "";
  error.value = "";
}

async function submit() {
  if (!selected.value) return;
  error.value = "";
  submitting.value = true;
  try {
    await login(selected.value.username, password.value);
  } catch (e) {
    error.value = (e as ApiError).message || "Incorrect password.";
  } finally {
    submitting.value = false;
  }
}

// Letter glyph color — deterministic per username so it's stable across reloads.
const GLYPHS = ["#4f86c6", "#e07b4f", "#5aab6e", "#a06bc4", "#c45a7b", "#6babc4"];
function glyphColor(username: string): string {
  let h = 0;
  for (let i = 0; i < username.length; i++) h = (h * 31 + username.charCodeAt(i)) >>> 0;
  return GLYPHS[h % GLYPHS.length]!;
}

// initial is the letter in the glyph. Taken from the display name, so it is the
// person's own initial, and tolerant of a name whose first character is not a
// letter rather than rendering something odd.
function initial(name: string): string {
  return (name.trim()[0] ?? "?").toUpperCase();
}
</script>

<template>
  <AuthScreen>
    <!-- User picker -->
    <AuthCard v-if="!selected">
      <Heading :level="3" as="h2">Who are you?</Heading>
      <p v-if="users.isLoading.value" class="text-sm text-muted-foreground">Loading…</p>
      <ul v-else class="-mx-3 space-y-1">
        <li v-for="u in (users.data.value?.users ?? [])" :key="u.id">
          <button
            type="button"
            class="flex w-full cursor-pointer items-center gap-3 rounded-full px-3 py-2 text-left hover:bg-muted focus-visible:outline-2 focus-visible:outline-selection"
            @click="pick(u)"
          >
            <span class="grid size-10 shrink-0 place-items-center rounded-full font-medium text-accent-foreground" :style="{ background: glyphColor(u.username) }" aria-hidden="true">
              {{ initial(u.display_name) }}
            </span>
            <span class="min-w-0 truncate font-medium">{{ u.display_name }}</span>
          </button>
        </li>
      </ul>
    </AuthCard>

    <!-- Password entry -->
    <AuthCard v-else as="form" @submit.prevent="submit">
      <Button type="button" variant="ghost" size="sm" class="-ml-3 self-start text-muted-foreground" @click="back">
        <ArrowLeft class="size-4" aria-hidden="true" /> Back
      </Button>
      <div class="flex items-center gap-3">
        <span class="grid size-10 shrink-0 place-items-center rounded-full font-medium text-accent-foreground" :style="{ background: glyphColor(selected.username) }" aria-hidden="true">
          {{ initial(selected.display_name) }}
        </span>
        <span class="min-w-0 truncate font-medium">{{ selected.display_name }}</span>
      </div>
      <Field label="Password">
        <Input v-model="password" type="password" autocomplete="current-password" required autofocus />
      </Field>
      <Button type="submit" :disabled="submitting" size="lg" class="mt-2">
        {{ submitting ? "Signing in…" : "Sign in" }}
      </Button>
      <p v-if="error" class="text-sm text-destructive" role="alert">{{ error }}</p>
      <Button :as="RouterLink" to="/recover" variant="ghost" size="sm" class="self-center text-muted-foreground">Forgot password?</Button>
    </AuthCard>
  </AuthScreen>
</template>
