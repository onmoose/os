<script setup lang="ts">
// HealthBanner is the global degraded-mode bar (HEALTH.md # Display; Synology-
// style, banner-not-modal — DECISIONS.md 2026-05-16; issue #12). It shows in the
// signed-in chrome whenever any error/critical health issue is active, naming
// the most severe one plus the count of the rest, and jumps to the full active-
// issue list on Home when clicked. It also owns the toast-on-clear (HEALTH.md #
// Clear: "no silent auto-recovery"): watching the shared health query, it
// announces each issue that disappears. Mounted once in AppShell; renders
// nothing in the healthy steady state.
import { computed, watch } from "vue";
import { useRouter } from "vue-router";
import { ChevronRight } from "lucide-vue-next";
import { useHealth } from "../useHealth";
import { pushSuccessToast } from "../toasts";
import type { HealthIssue } from "../api";

const { activeIssues, blockingIssues } = useHealth();
const router = useRouter();

const topSeverity = computed<"critical" | "error">(() =>
  blockingIssues.value.some((i) => i.severity === "critical") ? "critical" : "error",
);
const primary = computed<HealthIssue | undefined>(() =>
  blockingIssues.value.find((i) => i.severity === topSeverity.value),
);
const others = computed(() => Math.max(0, blockingIssues.value.length - 1));
const severityLabel = computed(() => (topSeverity.value === "critical" ? "Critical" : "Error"));

function goToIssues() {
  router.push({ path: "/", hash: "#health-issues" });
}

// Toast-on-clear: track the active set (key -> summary) and announce any issue
// that drops out. The first run only primes the baseline, so issues already
// active at mount don't toast.
const keyOf = (i: HealthIssue) => `${i.id} ${i.instance_key ?? ""}`;
const seen = new Map<string, string>();
let primed = false;
watch(
  activeIssues,
  (issues) => {
    const current = new Map(issues.map((i) => [keyOf(i), i.summary] as const));
    if (primed) {
      for (const [k, summary] of seen) {
        if (!current.has(k)) pushSuccessToast(`Resolved: ${summary}`);
      }
    }
    seen.clear();
    for (const [k, v] of current) seen.set(k, v);
    primed = true;
  },
  { immediate: true },
);
</script>

<template>
  <button v-if="blockingIssues.length" class="banner" :data-sev="topSeverity" @click="goToIssues">
    <span class="sev">{{ severityLabel }}</span>
    <span class="msg">{{ primary?.summary }}</span>
    <span v-if="others" class="more">+{{ others }} more</span>
    <ChevronRight class="chev" :size="16" aria-hidden="true" />
  </button>
</template>

<style scoped>
.banner {
  /* Above the wallpaper on Home. */
  position: relative;
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  gap: 0.6rem;
  width: 100%;
  padding: 0.55rem 1rem;
  border: none;
  border-bottom: 1px solid transparent;
  font-size: 0.85rem;
  text-align: left;
  cursor: pointer;
}
/* error → warning, critical → destructive (the muted status tokens): a light
   tint of the token over the canvas for the bar, the solid token for the badge
   and text. Same mapping as HomeView's health severities. */
.banner[data-sev="error"] {
  background: color-mix(in oklch, var(--color-warning) 12%, var(--color-background));
  border-bottom-color: color-mix(in oklch, var(--color-warning) 35%, var(--color-background));
  color: var(--color-warning);
}
.banner[data-sev="critical"] {
  background: color-mix(in oklch, var(--color-destructive) 12%, var(--color-background));
  border-bottom-color: color-mix(in oklch, var(--color-destructive) 35%, var(--color-background));
  color: var(--color-destructive);
}
.sev {
  flex: 0 0 auto;
  padding: 0.05rem 0.45rem;
  border-radius: 999px;
  font-size: 0.68rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--color-accent-foreground);
}
.banner[data-sev="error"] .sev { background: var(--color-warning); }
.banner[data-sev="critical"] .sev { background: var(--color-destructive); }
.msg {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-weight: 500;
}
.more { flex: 0 0 auto; opacity: 0.85; font-size: 0.78rem; }
.chev { flex: 0 0 auto; opacity: 0.7; }
.banner:hover { filter: brightness(0.98); }
</style>
