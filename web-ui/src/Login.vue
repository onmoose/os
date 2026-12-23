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
  <main class="auth">
    <Heading :level="1" class="mb-8 text-center">moose</Heading>

    <!-- User picker -->
    <div v-if="!selected" class="card">
      <h2>Who are you?</h2>
      <p v-if="users.isLoading.value" class="hint">Loading…</p>
      <ul v-else class="user-list">
        <li
          v-for="u in (users.data.value?.users ?? [])"
          :key="u.id"
          class="user-item"
          @click="pick(u)"
        >
          <span class="glyph" :style="{ background: glyphColor(u.username) }">
            {{ initial(u.display_name) }}
          </span>
          <span class="name">{{ u.display_name }}</span>
        </li>
      </ul>
    </div>

    <!-- Password entry -->
    <form v-else class="card" @submit.prevent="submit">
      <button type="button" class="back" @click="back">← Back</button>
      <div class="selected-user">
        <span class="glyph" :style="{ background: glyphColor(selected.username) }">
          {{ initial(selected.display_name) }}
        </span>
        <span class="name">{{ selected.display_name }}</span>
      </div>
      <Field label="Password">
        <Input
          v-model="password"
          type="password"
          autocomplete="current-password"
          required
          autofocus
        />
      </Field>
      <Button type="submit" :disabled="submitting" size="lg" class="mt-2">
        {{ submitting ? "Signing in…" : "Sign in" }}
      </Button>
      <p v-if="error" class="error">{{ error }}</p>
      <RouterLink to="/recover" class="forgot">Forgot password?</RouterLink>
    </form>
  </main>
</template>

<style>
/* Login-specific styles (auth base styles live in style.css). Colors come from
   the semantic tokens; the per-user glyph hue is intentional identity
   accent (AUTH.md user-list pattern), set inline from Login.vue. */
.auth .user-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 0.4rem; }
.auth .user-item { display: flex; align-items: center; gap: 0.75rem; padding: 0.6rem 0.75rem; border-radius: 9999px; cursor: pointer; }
.auth .user-item:hover { background: var(--color-muted); }
.auth .glyph { width: 2rem; height: 2rem; border-radius: 50%; display: flex; align-items: center; justify-content: center; font-size: 0.95rem; font-weight: 500; color: var(--color-accent-foreground); flex-shrink: 0; }
.auth .name { font-size: 0.95rem; color: var(--color-foreground); }
.auth .selected-user { display: flex; align-items: center; gap: 0.75rem; padding: 0.25rem 0; }
.auth .back { align-self: flex-start; background: none; border: none; color: var(--color-muted-foreground); font-size: 0.85rem; cursor: pointer; padding: 0; margin-bottom: 0.25rem; }
.auth .back:hover { color: var(--color-foreground); }
.auth .forgot { align-self: center; color: var(--color-muted-foreground); font-size: 0.85rem; text-decoration: none; margin-top: 0.25rem; }
.auth .forgot:hover { color: var(--color-foreground); }
</style>
