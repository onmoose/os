<script setup lang="ts">
// Settings → Installed apps → one instance. The per-app management page: header
// (logo, name, description), the action row (Open / Stop·Start / Uninstall),
// and the logs at the bottom. Rendered inside the Settings shell as a nested
// route (/settings/apps/:id), so the left nav stays put.
//
// Two data sources: GET /apps/{id} for the live instance (state, scope, url),
// and GET /catalog/{manifest_id} for the logo + description. The catalog lookup
// is best-effort: a Door-2 (custom) app has no catalog entry, so it falls back
// to the generic glyph and no description.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { useRoute, useRouter, RouterLink } from "vue-router";
import { useQuery, useMutation, useQueryClient } from "@tanstack/vue-query";
import { AppWindow, Check, ChevronDown, ChevronsUpDown, ExternalLink, TriangleAlert } from "lucide-vue-next";
import {
  SwitchRoot,
  SwitchThumb,
  SelectRoot,
  SelectTrigger,
  SelectPortal,
  SelectContent,
  SelectViewport,
  SelectItem,
  SelectItemText,
  SelectItemIndicator,
} from "reka-ui";
import { api, waitForJob, type Instance, type CatalogDetail, type Job, type MailProviderOption, type AppSecrets, type AppSecret, type AppConfig, type AppConfigField, type AppConfigUpdate, type AIBinding, type AppAIBinding, type AIProvider, type Exposure } from "@/api";
import { COMPATIBLE, aiSlots, bindingOf, choiceFromBinding, claimedEnvs, fillableSlots, sameBinding, type AIChoice, type AISlot } from "@/aiProviders";
import AISlotPicker from "@/components/AISlotPicker.vue";
import { useAuth, isHosted, upgradeBoxURL } from "@/auth";
import MailProviderLogo from "@/components/MailProviderLogo.vue";
import AppFolders from "@/components/AppFolders.vue";
import AppLogs from "@/components/AppLogs.vue";
import Button from "@/components/ui/Button.vue";
import PermissionList from "@/components/PermissionList.vue";
import { wantLines } from "@/installSteps";
import { failedStep } from "@/updates";
import RollbackButton from "@/components/RollbackButton.vue";

const route = useRoute();
const router = useRouter();
const qc = useQueryClient();
const { currentUser } = useAuth();

const id = computed(() => String(route.params.id));

const appQuery = useQuery({
  queryKey: computed(() => ["apps", id.value]),
  queryFn: () => api.get<Instance>(`/apps/${id.value}`),
});
const app = computed(() => appQuery.data.value ?? null);

// Catalog lookup for logo + description. Best-effort: disabled until we know the
// manifest id, no retry (a Door-2 app legitimately 404s here), and any failure
// just leaves the glyph + "No description" fallback in place.
const catalogQuery = useQuery({
  queryKey: computed(() => ["catalog", app.value?.manifest_id]),
  queryFn: () => api.get<CatalogDetail>(`/catalog/${app.value!.manifest_id}`),
  enabled: computed(() => !!app.value?.manifest_id),
  retry: false,
});
const detail = computed(() => catalogQuery.data.value ?? null);

const brokenIcon = ref(false);
watch(id, () => { brokenIcon.value = false; });

// Authorization mirrors the brain: admins control any app; a member controls
// (and reads logs of) only their own personal instance. The list is already
// server-scoped, so a member never lands here for an app they can't see.
const canControl = computed(
  () => currentUser.value?.role === "admin" || app.value?.scope === "personal",
);

const running = computed(() => app.value?.state === "running");
const stopped = computed(() => app.value?.state === "stopped");
// `failed` shares the Start control as a click-to-retry (#154): the brain runs
// the identical Start transaction from `stopped` or `failed`. The logs below are
// the failure reason, so a retry from here isn't blind.
// `update_failed` (#631) is retried the same way: an update could not put the
// old version back, and Start finishes that first.
const failed = computed(() => app.value?.state === "failed" || app.value?.state === "update_failed");

function invalidate() {
  qc.invalidateQueries({ queryKey: ["apps"] });
  qc.invalidateQueries({ queryKey: ["apps", id.value] });
}

// awaitJob polls to terminal and throws on a failed job, so a job-level failure
// (e.g. compose up never goes healthy) surfaces via useMutation's isError.
// api.post only throws on the synchronous 4xx, not on a job that fails later.
async function awaitJob(job: Job): Promise<Job> {
  const done = await waitForJob(job.job_id);
  if (done.status === "failed") throw new Error(done.error?.message || "the operation failed");
  return done;
}

const stop = useMutation({
  mutationFn: async () => awaitJob(await api.post<Job>(`/apps/${id.value}/stop`)),
  onSettled: invalidate,
});

const start = useMutation({
  mutationFn: async () => awaitJob(await api.post<Job>(`/apps/${id.value}/start`)),
  onSettled: invalidate,
});

// Uninstall is destructive, so it's a two-step inline confirm rather than a bare
// button. On success we leave the now-dead detail page for the list.
const confirmingUninstall = ref(false);

// Logs start collapsed. They're a drill-down, not the first thing on the page.
// A link to #logs (View logs under a failed update, #634) opens them.
const logsOpen = ref(route.hash === "#logs");
watch(
  () => route.hash,
  (h) => {
    if (h === "#logs") logsOpen.value = true;
  },
);
const uninstall = useMutation({
  mutationFn: async () => awaitJob(await api.del<Job>(`/apps/${id.value}`)),
  onSuccess: () => {
    qc.invalidateQueries({ queryKey: ["apps"] });
    router.push("/settings/apps");
  },
});

// ── Updates (UPDATES.md # 4 and # 6, #631) ───────────────────────────────────
// The brain finds a new version in the catalog and says whether it can apply
// it (update.can_apply) or why not (update.reason). Update runs the same
// transaction as the box's own updates, as a job: the app is down for a
// moment, and a version that does not start is rolled back.
const appUpdate = computed(() => app.value?.update ?? null);
const updateApp = useMutation({
  mutationFn: async () => awaitJob(await api.post<Job>(`/apps/${id.value}/update`)),
  onSettled: invalidate,
});
// An update that asks for more access (#633) waits for a yes: the owner of
// a personal app, an admin for a household app (update.can_approve). The
// lines are the install screen's words (wantLines). Allow & update runs the
// same job as Update. Someone who cannot allow it (an admin looking at
// another person's app) is told whose yes it waits for.
const wants = computed(() => wantLines(appUpdate.value?.wants));
const needsApproval = computed(() => appUpdate.value?.status === "needs_approval");
const approveUpdate = useMutation({
  mutationFn: async () =>
    awaitJob(await api.post<Job>(`/apps/${id.value}/update/approve`, { version: appUpdate.value?.available_version })),
  onSettled: invalidate,
});
const waitsFor = computed(() => {
  if (app.value?.scope === "household") return "It waits for an admin to allow it.";
  return `It waits for ${app.value?.owner_username || "its owner"} to allow it. Only they can allow it.`;
});
const updating = computed(
  () => app.value?.state === "updating" || updateApp.isPending.value || approveUpdate.isPending.value,
);
const customApp = computed(() => app.value?.version === "custom");
const updateSummary = computed(() => {
  const u = appUpdate.value;
  if (customApp.value) return "This app was added by hand, so moose has no newer version of it.";
  if (updating.value) return "Updating. The app is down for a moment.";
  if (!u?.available_version) return "This is the newest version in the app store.";
  if (u.status === "available") return `Version ${u.available_version} is available.`;
  return `Version ${u.available_version} is in the app store. ${u.reason ?? ""}`.trim();
});
const failedAt = computed(() => {
  const at = appUpdate.value?.failed_at;
  return at ? new Date(at).toLocaleString() : "";
});
// The last good update, while it can be rolled back by hand (#634): 7 days
// after it, with the data from just before it.
const updatedAt = computed(() => {
  const at = appUpdate.value?.updated_at;
  return at ? new Date(at).toLocaleString() : "";
});
const rollbackUntil = computed(() => {
  const at = appUpdate.value?.rollback_until;
  return at ? new Date(at).toLocaleString() : "";
});

// The box's own updates of this app. On by default; off means the user
// updates it here, by hand.
const autoUpdate = computed<boolean>(() => app.value?.auto_update ?? true);
const setAutoUpdate = useMutation({
  mutationFn: (enabled: boolean) => api.put<Instance>(`/apps/${id.value}/auto-update`, { enabled }),
  onSettled: invalidate,
});

const busy = computed(
  () =>
    stop.isPending.value ||
    start.isPending.value ||
    uninstall.isPending.value ||
    updateApp.isPending.value ||
    approveUpdate.isPending.value,
);

// ── Access mode (#306/#307, ENVIRONMENT.md # Per-app owner-only access) ───────
// Hosted-only per-app toggle between "Only me" (restricted: the box login gates
// the app) and "Public" (anyone with the link). Gated to the hosted profile
// (the endpoint 404s on the appliance, which has no public app subdomains) and to
// canControl (owner-or-admin, the same gate the brain re-checks). The PUT echoes
// the updated instance, so invalidate refreshes the detail + list without a job.
const exposure = computed<Exposure>(() => app.value?.exposure ?? "public");
const exposureOptions: { value: Exposure; label: string }[] = [
  { value: "restricted", label: "Only me" },
  { value: "public", label: "Public" },
];
const setExposure = useMutation({
  mutationFn: (next: Exposure) => api.put<Instance>(`/apps/${id.value}/exposure`, { exposure: next }),
  onSettled: invalidate,
});
// Paths the app's manifest keeps open to anyone even while the app is "Only me"
// (#415, an app whose API is token-authed and whose UI is session-authed). The
// label must say so: "Only me" would otherwise claim a narrower app than the box
// is really serving. It says *that* some paths are open, not which ones: the list
// is manifest detail nobody acts on from this page, and naming it turned one
// sentence into a wall. Empty for almost every app.
const publicPaths = computed<string[]>(() => app.value?.public_paths ?? []);
// The manifest locks this app to Only me (#660, access.owner_only), and the
// brain refuses to make it public. So there is no toggle, only the sentence.
const exposureLocked = computed(() => app.value?.exposure_locked ?? false);
const accessSummary = computed(() => {
  // A locked app's declared public paths still skip the login, so the
  // public-path line wins over "always private".
  if (exposureLocked.value && publicPaths.value.length === 0) return "Only you can open it. Visitors sign in to your box first. This app is always private to you.";
  if (exposure.value === "public") return "Anyone with the link can open it.";
  if (publicPaths.value.length > 0) {
    return "Only you can open the app. Visitors sign in to your box first. Some app paths are open to the public, so tools outside your box can reach them.";
  }
  return "Only you can open it. Visitors sign in to your box first.";
});

// ── Automatic restart (#598, HEALTH.md # Automatic restart) ──────────────────
// The brain restarts an app that stays unresponsive. The owner (or an admin)
// can turn that off while they fix the app by hand. Both profiles. The PUT
// echoes the updated instance, so invalidate refreshes the page without a job.
const autoRestart = computed<boolean>(() => app.value?.auto_restart ?? true);
const setAutoRestart = useMutation({
  mutationFn: (enabled: boolean) => api.put<Instance>(`/apps/${id.value}/auto-restart`, { enabled }),
  onSettled: invalidate,
});

// ── Outgoing email (SERVICE_PROVISIONING.md # BYO outgoing mail) ─────────────
// Shown only for mail-capable apps (mail_supported comes from GET /apps/{id}).
// The options endpoint lists the caller's own accounts, the only ones the
// brain lets them bind: an admin rebinding a household app picks from the
// admin's own accounts. A rebind recreates the app's containers (env is read
// at container create), hence the job + hint below.
const mailOptions = useQuery({
  queryKey: ["mail-provider-options"],
  queryFn: () => api.get<{ providers: MailProviderOption[] }>("/mail-providers/options"),
  enabled: computed(() => !!app.value?.mail_supported && canControl.value),
});

const rebindMail = useMutation({
  mutationFn: async (providerId: string) =>
    awaitJob(await api.put<Job>(`/apps/${id.value}/mail-binding`, { provider_id: providerId })),
  onSettled: invalidate,
});

// "None" needs a value the picker can carry, and reka-ui reserves the empty
// string (it is how a Select is cleared), so the unbound state travels as this
// sentinel and turns back into "" on the way to the brain.
const NO_PROVIDER = "__none__";
const mailProviders = computed<MailProviderOption[]>(() => mailOptions.data.value?.providers ?? []);
const boundProvider = computed(() => mailProviders.value.find((p) => p.id === app.value?.mail_provider_id));
// The binding and the account list arrive from two different requests, so there
// is a window where the app IS bound and the list that names the account has not
// landed. The trigger must not fill that window with "None": it is a definite
// claim, and acting on it costs a rebind and an app restart.
//
// The picker opens only once that list has actually arrived: isSuccess, not
// "not loading". A failed request leaves the same empty list as a pending one,
// and an enabled picker over an empty list offers exactly one action: unbind.
const mailListReady = computed(() => mailOptions.isSuccess.value);
const mailLabel = computed(() => {
  if (boundProvider.value) return boundProvider.value.label;
  if (!app.value?.mail_provider_id) return "None (email features off)";
  if (mailOptions.isError.value) return "Account list unavailable";
  // Bound, the list has arrived, and the account is not in it: another user
  // added it (accounts are per user, and the list is only the caller's own).
  // The picker still works; choosing one replaces it with an account of the
  // caller's.
  return mailOptions.isLoading.value ? "Loading…" : "Someone else's account";
});

// ── Setup secrets (#152, SERVICE_PROVISIONING.md # Env-var injection) ─────────
// Owner-visible per-instance secrets a self-auth app declared `show: true`: the
// bootstrap credential the user reads to finish first sign-in. Gated to the same
// owner-or-admin rule as the controls (canControl); the brain re-checks. The
// section hides itself when the app declares none (the list comes back empty).
const secretsQuery = useQuery({
  queryKey: computed(() => ["app-secrets", id.value]),
  queryFn: () => api.get<AppSecrets>(`/apps/${id.value}/secrets`),
  enabled: computed(() => canControl.value),
});
const secrets = computed(() => secretsQuery.data.value?.secrets ?? []);

// Masked by default. Revealed per-secret on demand so the value isn't shoulder-
// surfaced just by opening the page. A reassigned Set keeps the template reactive.
const revealed = ref(new Set<string>());
function toggleReveal(name: string) {
  const next = new Set(revealed.value);
  if (next.has(name)) next.delete(name);
  else next.add(name);
  revealed.value = next;
}

// Copy is best-effort: navigator.clipboard is unavailable on the HTTP-only
// .local origin, so the value stays select-all on screen as the fallback.
const copied = ref<string | null>(null);
async function copySecret(s: AppSecret) {
  try {
    await navigator.clipboard.writeText(s.value);
    copied.value = s.name;
    setTimeout(() => {
      if (copied.value === s.name) copied.value = null;
    }, 1500);
  } catch {
    // No clipboard on an insecure context. The value is on screen to copy by hand.
  }
}

// ── Settings: user-supplied config (APP_MANIFEST.md # D4) ───────────────────
// Fields the app declared a `config:` block for (an API token, a model picker).
// GET never returns a secret's value (only `set`), so secrets show as set/not-set
// with a Replace affordance; non-secret values are editable inline. Save sends a
// PARTIAL update (only the fields the user actually changed), so an untouched
// secret is never resent (we don't have it) and never accidentally cleared. The
// PUT restarts the app as a job. Gated to canControl; the brain re-checks.
const configQuery = useQuery({
  queryKey: computed(() => ["app-config", id.value]),
  queryFn: () => api.get<AppConfig>(`/apps/${id.value}/config`),
  enabled: computed(() => canControl.value),
});
const configFields = computed<AppConfigField[]>(() => configQuery.data.value?.fields ?? []);

// ── LLM providers (INSTALL_SETUP.md piece 4) ─────────────────────────────────
// A role-tagged AI slot is drawn with the same tiles and pickers as the setup
// page (AISlotPicker), not as raw fields. A slot that has values but no
// binding (typed by hand, or installed before roles) stays raw fields, marked
// "set by hand", with a way to pick an account instead. With no provider data
// every unbound field is a plain field, as on the setup page. Picking,
// changing or removing a provider is saved with the fields in one request, so
// a swap is one restart.
//
// A bound slot always shows, even when its provider has left the provider
// data (or the data did not load): the user must be able to repair it. Such a
// binding gets its own card with the account, a line saying the provider is
// not listed, and Remove, which sends the account_id "" clear. When another
// provider fits the slot, the pickers are there too, so the user can pick a
// new account instead.
const providersQuery = useQuery({
  queryKey: ["ai-providers"],
  queryFn: () => api.get<{ providers: AIProvider[] | null }>("/ai-providers"),
  enabled: computed(() => canControl.value && aiSlots(configFields.value).length > 0),
  staleTime: 5 * 60_000,
  retry: 1,
  refetchOnWindowFocus: false,
});
const providers = computed(() => providersQuery.data.value?.providers ?? []);
const aiBindings = computed(() => configQuery.data.value?.ai_bindings ?? []);

// What moose's AI last said about an app's key, beyond the sentence the box
// sends. A used-up window says when it opens again; a box with no moose AI plan
// gets a link to its page in the account, which only the owner is given.
// [placeholder] wording: the owner settles it.
function aiOpensAt(b: AppAIBinding): string {
  return b.code === "usage_window_reached" && b.opens_at ? new Date(b.opens_at).toLocaleString() : "";
}
function aiAccountLink(b: AppAIBinding): string {
  return b.code === "antler_required" ? upgradeBoxURL() : "";
}

// A used-up window's refusal holds only until the window opens. At that time the
// page stops showing it and asks the box again, so a page left open does not
// keep a refusal that no longer applies.
const nowMs = ref(Date.now());
let windowTimer: ReturnType<typeof setTimeout> | undefined;
function windowOpensMs(b: AppAIBinding): number {
  return b.code === "usage_window_reached" && b.opens_at ? Date.parse(b.opens_at) : NaN;
}
function armWindowTimer() {
  clearTimeout(windowTimer);
  nowMs.value = Date.now();
  const next = Math.min(...aiBindings.value.map(windowOpensMs).filter((t) => t > nowMs.value));
  if (!Number.isFinite(next)) return;
  // setTimeout holds at most 2^31-1 ms; a later time is reached in steps.
  windowTimer = setTimeout(
    () => {
      armWindowTimer();
      if (Date.now() >= next) void configQuery.refetch();
    },
    Math.min(next - nowMs.value + 1000, 2 ** 31 - 1),
  );
}
watch(aiBindings, armWindowTimer, { immediate: true });
onBeforeUnmount(() => clearTimeout(windowTimer));
const aiMessages = computed(() => aiBindings.value.filter((b) => b.message && !(windowOpensMs(b) <= nowMs.value)));
const candidateSlots = computed(() => aiSlots(configFields.value));
const slots = computed(() =>
  providers.value.length > 0 ? fillableSlots(candidateSlots.value, providers.value) : [],
);

function slotHasValues(slot: AISlot): boolean {
  return slot.fields.some((f) => configFields.value.find((c) => c.app_env === f.app_env)?.set);
}
function isBound(slot: AISlot): boolean {
  return aiBindings.value.some((b) => b.slot === slot.id);
}

// providerListed: the binding's provider still has a tile. An
// openai_compatible account is the Other tile, which is always there.
function providerListed(b: AppAIBinding): boolean {
  return b.provider_id === COMPATIBLE || providers.value.some((p) => p.id === b.provider_id);
}

// orphans are the bindings whose provider has no tile now. They get their
// own card, and their fields are never raw inputs (the brain refuses a typed
// value for a bound slot).
const orphans = computed(() => aiBindings.value.filter((b) => !providerListed(b)));
const orphanFields = computed(() => {
  const out = new Set<string>();
  for (const b of orphans.value) {
    for (const f of candidateSlots.value.find((x) => x.id === b.slot)?.fields ?? []) out.add(f.app_env);
  }
  return out;
});

// pickInstead holds the "set by hand" slots the user asked to fill from an
// account instead.
const pickInstead = ref(new Set<string>());
// clearing holds the orphan slots the user asked to remove on save.
const clearing = ref(new Set<string>());
const pickerSlots = computed(() =>
  slots.value.filter((s) => isBound(s) || !slotHasValues(s) || pickInstead.value.has(s.id)),
);
const handSlots = computed(() => slots.value.filter((s) => !pickerSlots.value.includes(s)));
const claimed = computed(() => new Set([...claimedEnvs(pickerSlots.value), ...orphanFields.value]));
const plainFields = computed(() => configFields.value.filter((f) => !claimed.value.has(f.app_env)));

// fieldBlocks draws the raw fields: one block per "set by hand" slot, then
// the other plain fields.
const fieldBlocks = computed(() => {
  const inHand = new Set(handSlots.value.flatMap((s) => s.fields.map((f) => f.app_env)));
  const blocks: { slot?: AISlot; fields: AppConfigField[] }[] = handSlots.value.map((s) => ({
    slot: s,
    fields: plainFields.value.filter((f) => s.fields.some((x) => x.app_env === f.app_env)),
  }));
  const rest = plainFields.value.filter((f) => !inHand.has(f.app_env));
  if (rest.length > 0) blocks.push({ fields: rest });
  return blocks;
});

function pickAccountInstead(slot: AISlot) {
  pickInstead.value = new Set(pickInstead.value).add(slot.id);
}

function toggleClear(slot: string) {
  const next = new Set(clearing.value);
  if (next.has(slot)) next.delete(slot);
  else next.add(slot);
  clearing.value = next;
}

// orphanAccount names the account of a binding whose provider is gone.
function orphanAccount(b: AppAIBinding): string {
  return b.mine ? b.account_label || "Your account" : "Someone else's account";
}

// aiChoices is the pickers' state, keyed by slot, seeded from the bindings.
// It is seeded when the page opens an app, and again only when the user has
// no unsaved choice, or right after a save. A background refetch must not
// throw away what the user picked.
const aiChoices = ref<Record<string, AIChoice>>({});
let seededJSON = "";
let seededFor = "";
let reseedAfterSave = false;
const pickersDirty = () =>
  JSON.stringify(aiChoices.value) !== seededJSON || pickInstead.value.size > 0 || clearing.value.size > 0;
watch(
  [aiBindings, slots, id],
  () => {
    if (seededFor === id.value && !reseedAfterSave && pickersDirty()) return;
    const next: Record<string, AIChoice> = {};
    for (const b of aiBindings.value) {
      if (slots.value.some((s) => s.id === b.slot)) next[b.slot] = choiceFromBinding(b);
    }
    aiChoices.value = next;
    seededJSON = JSON.stringify(next);
    seededFor = id.value;
    reseedAfterSave = false;
    pickInstead.value = new Set();
    clearing.value = new Set();
  },
  { immediate: true },
);

// bindingChanges is the ai_bindings part of the save: a slot whose account or
// models changed, a bound slot whose provider was removed in the pickers, and
// an orphan binding the user removed (each a clear). A "set by hand" slot the
// user switched to pickers but left empty keeps its values, so it is not
// sent.
function bindingChanges(): AIBinding[] {
  const out: AIBinding[] = [];
  const sent = new Set<string>();
  for (const s of pickerSlots.value) {
    const c = aiChoices.value[s.id];
    const orig = aiBindings.value.find((b) => b.slot === s.id);
    if (c) {
      const next = bindingOf(s, c);
      if (!orig || !sameBinding(s, orig, next)) {
        out.push(next);
        sent.add(s.id);
      }
    } else if (orig) {
      out.push({ slot: s.id, account_id: "" });
      sent.add(s.id);
    }
  }
  for (const slot of clearing.value) {
    if (!sent.has(slot)) out.push({ slot, account_id: "" });
  }
  return out;
}

const setupMissing = computed(() => configQuery.data.value?.missing ?? []);

// edits is the local buffer: non-secret fields start at their stored value;
// secret fields start empty and only carry a value once the user hits Replace.
// replacing tracks which secrets are mid-edit (showing an input vs the set badge).
const edits = ref<Record<string, string>>({});
const replacing = ref<Set<string>>(new Set());

watch(
  configFields,
  (fields) => {
    const next: Record<string, string> = {};
    for (const f of fields) next[f.app_env] = f.secret ? "" : f.value;
    edits.value = next;
    replacing.value = new Set();
  },
  { immediate: true },
);

function startReplace(appEnv: string) {
  const next = new Set(replacing.value);
  next.add(appEnv);
  replacing.value = next;
  edits.value[appEnv] = "";
}
function cancelReplace(appEnv: string) {
  const next = new Set(replacing.value);
  next.delete(appEnv);
  replacing.value = next;
  edits.value[appEnv] = "";
}

// changedFields is the partial-update payload: a non-secret field whose buffer
// differs from its stored value, and a secret only when the user typed a new,
// non-empty value (a blank Replace box is ignored; we never blank a secret here).
function changedFields(): Record<string, string> {
  const out: Record<string, string> = {};
  for (const f of plainFields.value) {
    const v = edits.value[f.app_env] ?? "";
    if (f.secret) {
      if (replacing.value.has(f.app_env) && v !== "") out[f.app_env] = v;
    } else if (v !== f.value) {
      out[f.app_env] = v;
    }
  }
  return out;
}
const dirty = computed(() => Object.keys(changedFields()).length > 0 || bindingChanges().length > 0);

// Block Save if a required NON-secret field has been cleared, because the brain would
// 422 it. A required secret is already set (install enforced it) and can only be
// replaced, never blanked from here, so it never gates Save.
const configValid = computed(() =>
  plainFields.value.every(
    (f) => !f.required || f.secret || (edits.value[f.app_env] ?? "").trim() !== "",
  ),
);

const saveConfig = useMutation({
  mutationFn: async () => {
    const body: AppConfigUpdate = { fields: changedFields() };
    const bindings = bindingChanges();
    if (bindings.length > 0) body.ai_bindings = bindings;
    return awaitJob(await api.put<Job>(`/apps/${id.value}/config`, body));
  },
  onSuccess: () => {
    // The saved choices are the new starting point, so the refetch may seed.
    reseedAfterSave = true;
  },
  onSettled: () => {
    invalidate();
    qc.invalidateQueries({ queryKey: ["app-config", id.value] });
    // An account's used_by list changes with a binding.
    qc.invalidateQueries({ queryKey: ["ai-accounts"] });
  },
});
</script>

<template>
  <div class="flex flex-1 flex-col gap-8 pt-2">
    <RouterLink to="/settings/apps" class="inline-block text-sm text-muted-foreground hover:text-foreground">
      ← Installed apps
    </RouterLink>

    <p v-if="appQuery.isLoading.value" class="text-sm text-muted-foreground">Loading…</p>
    <p v-else-if="appQuery.isError.value" class="text-sm text-destructive">
      Couldn't load this app. {{ (appQuery.error.value as Error)?.message }}
    </p>

    <template v-else-if="app">
      <!-- Header: logo · name/description · state -->
      <header class="flex flex-col gap-5 sm:flex-row sm:items-center">
        <div
          class="grid size-20 shrink-0 place-items-center overflow-hidden rounded-3xl border border-border bg-card text-muted-foreground"
        >
          <img
            v-if="detail?.icon_url && !brokenIcon"
            :src="detail.icon_url"
            :alt="`${app.name} icon`"
            class="size-full object-cover"
            @error="brokenIcon = true"
          />
          <AppWindow v-else class="size-9" />
        </div>

        <div class="min-w-0 flex-1">
          <h1 class="text-xl font-semibold">{{ app.name }}</h1>
          <p v-if="detail?.short_description" class="mt-0.5 text-sm text-muted-foreground">
            {{ detail.short_description }}
          </p>
          <!-- The app's address, written out. The Open button below is a one-click
               path, but it hides the URL and only exists while the app runs. This
               shows the link itself, so it can be opened in a new tab, copied with
               a right-click, or read out to another device. Clipboard copy is not
               offered: navigator.clipboard is unavailable on the HTTP-only .local
               origin, so right-click copy is the reliable path. -->
          <a
            v-if="app.url"
            :href="app.url"
            target="_blank"
            rel="noopener"
            class="mt-1 inline-flex max-w-full items-center gap-1.5 text-sm text-muted-foreground underline underline-offset-2 hover:text-foreground"
          >
            <span class="truncate">{{ app.url }}</span>
            <ExternalLink class="size-3.5 shrink-0" />
          </a>
          <p class="mt-1 text-xs uppercase tracking-wide text-muted-foreground">{{ app.state }}</p>
        </div>
      </header>

      <!-- Action row -->
      <section class="flex flex-wrap items-center gap-2">
        <!-- A real anchor, so it opens a new tab, but the same pill at the same
             size as the buttons beside it. -->
        <Button v-if="running" as="a" size="sm" :href="app.url" target="_blank" rel="noopener">
          Open
        </Button>

        <Button v-if="canControl && running" variant="secondary" size="sm" :disabled="busy" @click="stop.mutate()">
          {{ stop.isPending.value ? "Stopping…" : "Stop service" }}
        </Button>
        <Button
          v-else-if="canControl && (stopped || failed)"
          variant="secondary"
          size="sm"
          :disabled="busy"
          @click="start.mutate()"
        >
          <template v-if="failed">{{ start.isPending.value ? "Retrying…" : "Retry" }}</template>
          <template v-else>{{ start.isPending.value ? "Starting…" : "Start service" }}</template>
        </Button>

        <template v-if="canControl">
          <template v-if="confirmingUninstall">
            <span class="text-sm text-muted-foreground">Uninstall {{ app.name }}? This deletes its data.</span>
            <Button
              variant="secondary"
              size="sm"
              class="border-destructive text-destructive hover:bg-destructive/10"
              :disabled="busy"
              @click="uninstall.mutate()"
            >
              {{ uninstall.isPending.value ? "Uninstalling…" : "Confirm uninstall" }}
            </Button>
            <Button variant="ghost" size="sm" :disabled="busy" @click="confirmingUninstall = false">Cancel</Button>
          </template>
          <Button
            v-else
            variant="ghost"
            size="sm"
            class="text-destructive hover:bg-destructive/10"
            :disabled="busy"
            @click="confirmingUninstall = true"
          >
            Uninstall
          </Button>
        </template>
      </section>

      <!-- Action error surface (job failure / 409 / host 5xx) -->
      <p v-if="stop.isError.value" class="text-sm text-destructive">
        Couldn't stop: {{ (stop.error.value as Error)?.message }}
      </p>
      <p v-if="start.isError.value" class="text-sm text-destructive">
        Couldn't start: {{ (start.error.value as Error)?.message }}
      </p>
      <p v-if="uninstall.isError.value" class="text-sm text-destructive">
        Couldn't uninstall: {{ (uninstall.error.value as Error)?.message }}
      </p>

      <!-- Access mode: hosted-only Only-me / Public toggle. Hidden on the
           appliance (no public app subdomains) and for viewers who can't control
           the app. Switching re-writes the app's Caddy route via the brain. -->
      <section v-if="isHosted() && canControl" class="space-y-2">
        <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Access</h2>
        <div class="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">Who can open this app</div>
            <div class="text-xs text-muted-foreground">{{ accessSummary }}</div>
          </div>
          <div v-if="!exposureLocked" role="group" aria-label="Access mode" class="inline-flex shrink-0 rounded-lg border border-border p-0.5 text-sm">
            <button
              v-for="opt in exposureOptions"
              :key="opt.value"
              type="button"
              class="cursor-pointer rounded-md px-3 py-1 transition-colors disabled:cursor-default"
              :class="exposure === opt.value ? 'bg-accent text-accent-foreground' : 'text-muted-foreground hover:text-foreground'"
              :aria-pressed="exposure === opt.value"
              :disabled="setExposure.isPending.value || busy || opt.value === exposure"
              @click="setExposure.mutate(opt.value)"
            >
              {{ opt.label }}
            </button>
          </div>
          <!-- The manifest's own open paths (#415), listed only while the app is
               Only me: on a Public app every path is open, so naming a few would
               read as a limit that isn't there. The summary line above says THAT
               some paths are open; this says which. Badge shape ported from
               Tailwind Plus (elements/badges 13-small-with-border) with the palette
               mapped to moose's tokens, and set in mono because a path is a literal
               string someone types, like the secrets and env fields below. -->
          <div
            v-if="exposure === 'restricted' && publicPaths.length > 0"
            class="w-full border-t border-border pt-3"
          >
            <div class="text-xs text-muted-foreground">These paths stay open to anyone:</div>
            <ul class="mt-1.5 flex flex-wrap gap-1.5">
              <li
                v-for="path in publicPaths"
                :key="path"
                class="inline-flex items-center rounded-md bg-muted px-1.5 py-0.5 font-mono text-xs font-medium text-muted-foreground inset-ring inset-ring-border"
              >
                {{ path }}
              </li>
            </ul>
          </div>
        </div>
        <p v-if="setExposure.isError.value" class="text-sm text-destructive">
          Couldn't change access: {{ (setExposure.error.value as Error)?.message }}
        </p>
      </section>

      <!-- Automatic restart (#598): on by default; off while debugging by hand. -->
      <section v-if="canControl" class="space-y-2">
        <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Automatic restart</h2>
        <div class="flex items-center justify-between gap-4 rounded-xl border border-border bg-card px-4 py-3">
          <div class="min-w-0">
            <div class="text-sm font-medium">Restart it when it stops responding</div>
            <div class="text-xs text-muted-foreground">
              moose restarts the app if it does not respond for 5 minutes. Turn this off while you fix the app by hand.
            </div>
          </div>
          <SwitchRoot
            :model-value="autoRestart"
            aria-label="Restart the app when it stops responding"
            :disabled="setAutoRestart.isPending.value"
            class="relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border border-border bg-muted outline-none transition-colors data-[state=checked]:border-accent data-[state=checked]:bg-accent disabled:cursor-default"
            @update:model-value="(on: boolean) => setAutoRestart.mutate(on)"
          >
            <SwitchThumb
              class="pointer-events-none block size-4 translate-x-0.5 rounded-full bg-card shadow transition-transform data-[state=checked]:translate-x-[1.125rem]"
            />
          </SwitchRoot>
        </div>
        <p v-if="setAutoRestart.isError.value" class="text-sm text-destructive">
          Couldn't change automatic restart: {{ (setAutoRestart.error.value as Error)?.message }}
        </p>
      </section>

      <!-- Updates (#631): the version, a new one if the app store has it, the
           Update button when the brain can apply it, the last update that did
           not go through (and, #632, whether the nightly window paused it),
           and the automatic update switch. An update that asks for more
           access (#633) shows what it wants and Allow & update. -->
      <section v-if="canControl" class="space-y-2">
        <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Updates</h2>
        <div class="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">Version {{ app.version }}</div>
            <div class="text-xs text-muted-foreground">{{ updateSummary }}</div>
          </div>
          <Button
            v-if="appUpdate?.can_apply"
            size="sm"
            :disabled="busy || updating"
            @click="updateApp.mutate()"
          >
            {{ updating ? "Updating…" : `Update to ${appUpdate.available_version}` }}
          </Button>
          <Button
            v-else-if="needsApproval && appUpdate?.can_approve"
            size="sm"
            :disabled="busy || updating"
            @click="approveUpdate.mutate()"
          >
            {{ updating ? "Updating…" : "Allow & update" }}
          </Button>
          <div
            v-if="needsApproval && wants.length > 0 && !updating"
            class="w-full space-y-1 border-t border-border pt-3 text-xs text-muted-foreground"
          >
            <p class="font-medium text-foreground">{{ app.name }} {{ appUpdate?.available_version }} wants new access:</p>
            <PermissionList :lines="wants" />
            <p v-if="!appUpdate?.can_approve">{{ waitsFor }}</p>
            <p v-else-if="appUpdate?.declined">You chose to keep the current version. You can still allow it here.</p>
          </div>
          <div
            v-if="appUpdate?.failed_version && !updating"
            class="flex w-full items-start gap-2 border-t border-border pt-3 text-xs text-amber-700"
          >
            <TriangleAlert class="mt-0.5 size-3.5 shrink-0" />
            <span>
              The update to {{ appUpdate.failed_version }} did not go through<template v-if="failedAt"> ({{ failedAt }})</template>.
              {{ failedStep(appUpdate.failed_kind) }}
              {{ appUpdate.failed_message }}
              <template v-if="appUpdate.paused">
                Update is failing repeatedly. Paused. moose no longer tries it at night, but you can still update the app here.
              </template>
              <RouterLink :to="{ hash: '#logs' }" class="underline underline-offset-2 hover:text-foreground">View logs</RouterLink>
            </span>
          </div>
        </div>
        <div
          v-if="appUpdate?.updated_from && !updating"
          class="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3"
        >
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">Updated from {{ appUpdate.updated_from }}</div>
            <div class="text-xs text-muted-foreground">
              {{ app.name }} moved from {{ appUpdate.updated_from }} to {{ app.version }}<template v-if="appUpdate.updated_overnight"> overnight</template>, {{ updatedAt }}.
              If something does not work as before, you can go back to {{ appUpdate.updated_from }} until {{ rollbackUntil }}.
            </div>
          </div>
          <RollbackButton v-if="appUpdate.can_rollback" :app="app" />
        </div>
        <p v-if="updateApp.isError.value" class="text-sm text-destructive">
          Couldn't update: {{ (updateApp.error.value as Error)?.message }}
        </p>
        <p v-if="approveUpdate.isError.value" class="text-sm text-destructive">
          Couldn't update: {{ (approveUpdate.error.value as Error)?.message }}
        </p>
        <div v-if="!customApp" class="flex items-center justify-between gap-4 rounded-xl border border-border bg-card px-4 py-3">
          <div class="min-w-0">
            <div class="text-sm font-medium">Update it automatically</div>
            <div class="text-xs text-muted-foreground">
              When this is on, moose installs new versions of the app by itself, at night in the update window. When it is off, you update the app here.
            </div>
          </div>
          <SwitchRoot
            :model-value="autoUpdate"
            aria-label="Update the app automatically"
            :disabled="setAutoUpdate.isPending.value"
            class="relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border border-border bg-muted outline-none transition-colors data-[state=checked]:border-accent data-[state=checked]:bg-accent disabled:cursor-default"
            @update:model-value="(on: boolean) => setAutoUpdate.mutate(on)"
          >
            <SwitchThumb
              class="pointer-events-none block size-4 translate-x-0.5 rounded-full bg-card shadow transition-transform data-[state=checked]:translate-x-[1.125rem]"
            />
          </SwitchRoot>
        </div>
        <p v-if="setAutoUpdate.isError.value" class="text-sm text-destructive">
          Couldn't change automatic update: {{ (setAutoUpdate.error.value as Error)?.message }}
        </p>
      </section>

      <!-- Outgoing email: provider binding for mail-capable apps. -->
      <section v-if="app.mail_supported && canControl" class="space-y-2">
        <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Outgoing email</h2>
        <div class="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">Send email as</div>
            <div class="text-xs text-muted-foreground">
              {{ rebindMail.isPending.value ? "Applying. The app restarts briefly." : "Changing this restarts the app briefly." }}
            </div>
          </div>
          <!-- A listbox rather than a native <select>, because the choice is
               "which of my accounts", and an account is recognised by its
               provider's logo faster than by a name someone typed. Shape ported
               from Tailwind Plus (forms/select-menus 05-custom-with-avatar) with
               the palette on moose's tokens and the Headless UI primitives mapped
               to reka-ui, which is what this project already ships. -->
          <SelectRoot
            :model-value="app.mail_provider_id || NO_PROVIDER"
            :disabled="rebindMail.isPending.value || busy || !mailListReady"
            @update:model-value="(v) => rebindMail.mutate(v === NO_PROVIDER ? '' : String(v))"
          >
            <SelectTrigger
              aria-label="Email account"
              class="inline-flex w-56 max-w-full cursor-pointer items-center justify-between gap-2 rounded-lg border border-border bg-background px-2 py-1 text-left text-sm outline-none focus:border-accent disabled:cursor-default disabled:opacity-50"
            >
              <span class="flex min-w-0 items-center gap-2">
                <span v-if="boundProvider" class="flex size-5 shrink-0 items-center justify-center">
                  <MailProviderLogo :id="boundProvider.provider_type" :label="boundProvider.label" size="inline" />
                </span>
                <span class="truncate">{{ mailLabel }}</span>
              </span>
              <ChevronsUpDown class="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
            </SelectTrigger>

            <SelectPortal>
              <SelectContent
                position="popper"
                :side-offset="4"
                class="z-50 max-h-56 w-[var(--reka-select-trigger-width)] overflow-auto rounded-xl border border-border bg-card py-1 shadow-lg"
              >
                <SelectViewport>
                  <SelectItem
                    :value="NO_PROVIDER"
                    class="relative flex cursor-pointer items-center gap-2 py-2 pl-3 pr-9 text-sm outline-none data-[highlighted]:bg-muted"
                  >
                    <span class="size-5 shrink-0" aria-hidden="true" />
                    <SelectItemText>None (email features off)</SelectItemText>
                    <SelectItemIndicator class="absolute inset-y-0 right-0 flex items-center pr-3">
                      <Check class="size-4" aria-hidden="true" />
                    </SelectItemIndicator>
                  </SelectItem>
                  <SelectItem
                    v-for="p in mailProviders"
                    :key="p.id"
                    :value="p.id"
                    class="relative flex cursor-pointer items-center gap-2 py-2 pl-3 pr-9 text-sm outline-none data-[highlighted]:bg-muted"
                  >
                    <span class="flex size-5 shrink-0 items-center justify-center">
                      <MailProviderLogo :id="p.provider_type" :label="p.label" size="inline" />
                    </span>
                    <SelectItemText>{{ p.label }}</SelectItemText>
                    <SelectItemIndicator class="absolute inset-y-0 right-0 flex items-center pr-3">
                      <Check class="size-4" aria-hidden="true" />
                    </SelectItemIndicator>
                  </SelectItem>
                </SelectViewport>
              </SelectContent>
            </SelectPortal>
          </SelectRoot>
        </div>
        <p v-if="rebindMail.isError.value" class="text-sm text-destructive">
          Couldn't change the email account: {{ (rebindMail.error.value as Error)?.message }}
        </p>
      </section>

      <!-- Setup secrets: owner-visible bootstrap credentials for self-auth apps.
           Shown only when the app declared one (`show: true`); masked until the
           owner reveals it. -->
      <p v-if="secretsQuery.isError.value" class="text-sm text-destructive">
        Couldn't load secrets: {{ (secretsQuery.error.value as Error)?.message }}
      </p>
      <section v-if="canControl && secrets.length" class="space-y-2">
        <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Setup secrets</h2>
        <p class="text-xs text-muted-foreground">
          Use these to finish signing in to {{ app.name }} the first time. Keep them private.
        </p>
        <ul class="space-y-2">
          <li
            v-for="s in secrets"
            :key="s.name"
            class="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3"
          >
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-muted-foreground">{{ s.name }}</div>
              <div class="mt-0.5 break-all font-mono text-sm" :class="{ 'select-all': revealed.has(s.name) }">
                {{ revealed.has(s.name) ? s.value : "••••••••••••" }}
              </div>
            </div>
            <Button type="button" variant="secondary" size="sm" @click="toggleReveal(s.name)">
              {{ revealed.has(s.name) ? "Hide" : "Reveal" }}
            </Button>
            <Button type="button" variant="secondary" size="sm" @click="copySecret(s)">
              {{ copied === s.name ? "Copied" : "Copy" }}
            </Button>
          </li>
        </ul>
      </section>

      <!-- Settings: user-supplied config (APP_MANIFEST.md # D4). Hidden when the
           app declares no config: block. Non-secret values edit inline; secrets
           show set/not-set with a Replace box. Save sends only what changed and
           restarts the app. -->
      <p v-if="configQuery.isError.value" class="text-sm text-destructive">
        Couldn't load settings: {{ (configQuery.error.value as Error)?.message }}
      </p>
      <section v-if="canControl && configFields.length" class="space-y-2">
        <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Settings</h2>
        <p class="text-xs text-muted-foreground">Changing these restarts {{ app.name }} briefly.</p>

        <!-- Needs setup: what the brain says is missing, next to the pickers. -->
        <div
          v-if="configQuery.data.value?.needs_setup"
          class="flex gap-2 rounded-xl border border-amber-400 bg-amber-50 px-4 py-3 text-sm text-amber-800"
          role="status"
        >
          <TriangleAlert class="mt-0.5 size-4 shrink-0" aria-hidden="true" />
          <div>
            <p class="font-medium">{{ app.name }} needs setup.</p>
            <p v-for="m in setupMissing" :key="m">{{ m }}</p>
          </div>
        </div>

        <!-- Bindings whose provider has left the provider data. -->
        <div
          v-for="b in orphans"
          :key="`orphan-${b.slot}`"
          class="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-card px-4 py-3"
        >
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">{{ orphanAccount(b) }}</div>
            <div class="text-xs text-muted-foreground">
              <template v-if="clearing.has(b.slot)">This AI service is removed from {{ app.name }} when you save.</template>
              <template v-else-if="providers.length === 0">
                The list of AI services did not load, so this account cannot be changed here now. You can remove it.
              </template>
              <template v-else>
                Its AI service ({{ b.provider_id }}) is no longer listed. Remove it<template
                  v-if="pickerSlots.some((s) => s.id === b.slot)"
                >, or pick another account below</template>.
              </template>
            </div>
          </div>
          <Button type="button" variant="secondary" size="sm" @click="toggleClear(b.slot)">
            {{ clearing.has(b.slot) ? "Keep" : "Remove" }}
          </Button>
        </div>

        <!-- What moose's AI last said about this app's key, in plain words. -->
        <div
          v-for="b in aiMessages"
          :key="`ai-message-${b.slot}`"
          class="flex items-start gap-2 rounded-xl border border-warning/40 bg-warning/10 px-4 py-3 text-sm text-warning"
        >
          <TriangleAlert class="mt-0.5 size-4 shrink-0" aria-hidden="true" />
          <p>
            {{ b.message }}
            <template v-if="aiOpensAt(b)"> [placeholder] It opens again {{ aiOpensAt(b) }}.</template>
            <a
              v-if="aiAccountLink(b)"
              :href="aiAccountLink(b)"
              class="underline"
              data-testid="ai-account-link"
              >[placeholder] Open the account</a
            >
          </p>
        </div>

        <div v-if="pickerSlots.length" class="space-y-2 rounded-xl border border-border bg-card px-4 py-3">
          <div class="text-sm font-medium">AI services</div>
          <AISlotPicker v-model="aiChoices" :slots="pickerSlots" :providers="providers" :app-name="app.name" />
        </div>

        <template v-for="(block, bi) in fieldBlocks" :key="block.slot?.id ?? `plain-${bi}`">
          <div
            v-if="block.slot"
            class="flex flex-wrap items-center gap-3 rounded-xl border border-dashed border-border px-4 py-3"
          >
            <div class="min-w-0 flex-1">
              <div class="text-sm font-medium">AI service, set by hand</div>
              <div class="text-xs text-muted-foreground">
                These values were typed in, not taken from one of your accounts.
              </div>
            </div>
            <Button type="button" variant="secondary" size="sm" @click="pickAccountInstead(block.slot)">
              Pick an account instead
            </Button>
          </div>
          <div class="space-y-2">
            <div
              v-for="f in block.fields"
              :key="f.app_env"
              class="space-y-2 rounded-xl border border-border bg-card px-4 py-3"
            >
              <div>
                <div class="text-sm font-medium">
                  {{ f.title }}<span v-if="f.required" class="text-destructive"> *</span>
                </div>
                <div class="text-xs text-muted-foreground">{{ f.description }}</div>
                <div class="mt-0.5 font-mono text-xs text-muted-foreground">Sets {{ f.app_env }}</div>
              </div>

              <!-- secret: set/not-set badge + replace affordance -->
              <template v-if="f.secret">
                <div v-if="!replacing.has(f.app_env)" class="flex items-center gap-3">
                  <span class="text-sm text-muted-foreground">{{ f.set ? "•••••••• (set)" : "Not set" }}</span>
                  <Button type="button" variant="secondary" size="sm" @click="startReplace(f.app_env)">
                    {{ f.set ? "Replace" : "Set" }}
                  </Button>
                </div>
                <div v-else class="flex items-center gap-2">
                  <input
                    v-model="edits[f.app_env]"
                    type="password"
                    autocomplete="off"
                    placeholder="Enter a new value"
                    class="w-full rounded-lg border border-border bg-background px-3 py-1.5 text-sm outline-none focus:border-accent"
                  />
                  <Button type="button" variant="ghost" size="sm" @click="cancelReplace(f.app_env)">Cancel</Button>
                </div>
              </template>

              <!-- non-secret enum: select of declared options -->
              <select
                v-else-if="f.type === 'enum'"
                v-model="edits[f.app_env]"
                class="w-full rounded-lg border border-border bg-background px-3 py-1.5 text-sm outline-none focus:border-accent"
              >
                <option v-if="!f.required" value="">None</option>
                <option v-for="opt in (f.options ?? [])" :key="opt" :value="opt">{{ opt }}</option>
              </select>

              <!-- non-secret bool: toggle; value travels as "true"/"false" -->
              <SwitchRoot
                v-else-if="f.type === 'bool'"
                :model-value="edits[f.app_env] === 'true'"
                class="relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border border-border bg-muted outline-none transition-colors data-[state=checked]:border-accent data-[state=checked]:bg-accent"
                @update:model-value="(on: boolean) => (edits[f.app_env] = on ? 'true' : 'false')"
              >
                <SwitchThumb
                  class="pointer-events-none block size-4 translate-x-0.5 rounded-full bg-card shadow transition-transform data-[state=checked]:translate-x-[1.125rem]"
                />
              </SwitchRoot>

              <!-- non-secret text -->
              <input
                v-else
                v-model="edits[f.app_env]"
                type="text"
                class="w-full rounded-lg border border-border bg-background px-3 py-1.5 text-sm outline-none focus:border-accent"
              />
            </div>
          </div>
        </template>

        <div class="flex items-center gap-3">
          <Button
            type="button"
            size="sm"
            :disabled="!dirty || !configValid || saveConfig.isPending.value"
            @click="saveConfig.mutate()"
          >
            {{ saveConfig.isPending.value ? "Saving…" : "Save changes" }}
          </Button>
          <span v-if="saveConfig.isPending.value" class="text-xs text-muted-foreground">
            The app restarts briefly.
          </span>
        </div>
        <p v-if="saveConfig.isError.value" class="text-sm text-destructive">
          Couldn't save settings: {{ (saveConfig.error.value as Error)?.message }}
        </p>
      </section>

      <!-- Folders (#659): where each folder points, changed with the install's
           own folder step. Hidden for an app that uses no folders. -->
      <AppFolders v-if="canControl" :key="app.id" :id="app.id" :app-name="app.name" />

      <!-- Logs: collapsed by default; a full-width accordion row (styled like
           the Installed apps list rows) that expands the log panel on click. The
           chevron at the end rotates to signal expansion. -->
      <section v-if="canControl" id="logs" class="flex flex-col gap-2">
        <button
          type="button"
          class="flex w-full shrink-0 cursor-pointer items-center justify-between gap-3 rounded-xl border border-border bg-card px-4 py-3 text-sm hover:bg-muted"
          :aria-expanded="logsOpen"
          @click="logsOpen = !logsOpen"
        >
          <span class="font-medium">Logs</span>
          <ChevronDown class="size-4 shrink-0 text-muted-foreground transition-transform" :class="{ 'rotate-180': logsOpen }" />
        </button>
        <!-- Bounded scroll box (not a viewport-fill): at least 400px so there is
             always readable output, capped at 70vh so it stays in normal page
             flow. The page scrolls around it and the AppShell spacer clears the
             dock. A flex-1 fill would instead pin it to the viewport and, on a
             short screen, overflow its last rows behind the dock. -->
        <AppLogs v-if="logsOpen" :id="app.id" fill class="min-h-[400px] max-h-[70vh]" />
      </section>
    </template>
  </div>
</template>
