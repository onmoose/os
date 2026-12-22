<script setup lang="ts">
// Settings → Billing (hosted box, owner only, read-only): what this box is paying
// for, as the control plane last answered. From the top: the box, its extras,
// and Antler (the plan, its use and a change button, or "No plan" and a button to
// get one). Every button opens a page of the control plane in a new tab; nothing
// is changed here, and no other sizes or plans are listed.
//
// The page asks the box when it opens and when the tab gets focus back (the
// owner comes back from changing something). The box reads from the control plane
// on that ask, at most once in a few seconds. When the answer is old, or the
// control plane could not be reached, the page says when it was read and shows
// what it has.
import { computed } from "vue";
import { useQuery } from "@tanstack/vue-query";
import { ExternalLink } from "lucide-vue-next";
import { api, ApiError, type Billing } from "@/api";
import Button from "@/components/ui/Button.vue";

const q = useQuery({
  queryKey: ["billing", "page"],
  queryFn: () => api.get<Billing>("/billing?refresh=true"),
  refetchOnWindowFocus: "always",
  staleTime: 0,
  retry: false,
});
const b = computed(() => q.data.value);
// A 403 or 404 means this account cannot see the page (not the owner, or a box
// with no billing), which the menu already hides; a typed address gets a plain
// line.
const denied = computed(() => q.error.value instanceof ApiError && [403, 404].includes(q.error.value.status));

// money is a price in the currency's smallest unit as "€9.90 a month".
function money(p: { amount: number; currency: string; interval: string }): string {
  let amount: string;
  try {
    amount = new Intl.NumberFormat(undefined, { style: "currency", currency: p.currency.toUpperCase() }).format(p.amount / 100);
  } catch {
    amount = `${(p.amount / 100).toFixed(2)} ${p.currency.toUpperCase()}`;
  }
  return p.interval === "month" ? `${amount} a month` : p.interval ? `${amount} per ${p.interval}` : amount;
}

const readAt = computed(() => (b.value && b.value.read_at ? new Date(b.value.read_at * 1000).toLocaleString() : ""));

function opensAt(iso: string | undefined): string {
  return iso ? new Date(iso).toLocaleString() : "";
}

type Row = { label: string; used: number; opens: string };
const usage = computed<Row[]>(() => {
  const u = b.value?.antler?.usage;
  if (!u) return [];
  const rows: [string, { used_percent: number; opens_at?: string } | undefined][] = [
    ["This period", u.period],
    ["5 hours", u.five_hours],
    ["This week", u.week],
  ];
  // One whole number serves the text, the bar and the reopening time, so 99.6 is
  // never shown as "100% used" without the time it opens (and 100 always has it).
  return rows.flatMap(([label, w]) => {
    if (!w) return [];
    const used = Math.min(100, Math.floor(w.used_percent));
    return [{ label, used, opens: used >= 100 ? opensAt(w.opens_at) : "" }];
  });
});
</script>

<template>
  <section class="space-y-4">
    <h2 class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Billing</h2>

    <p v-if="denied" class="text-sm text-muted-foreground">Only the owner of this box can see its billing.</p>
    <p v-else-if="q.isPending.value" class="text-sm text-muted-foreground">Loading…</p>
    <p v-else-if="q.isError.value" class="text-sm text-destructive">Billing could not be loaded.</p>
    <p v-else-if="b && !b.billed && !b.read_at" class="text-sm text-muted-foreground">
      Billing has not been read yet. {{ b.unreachable ? "The control plane could not be reached." : "" }}
    </p>
    <p v-else-if="b && !b.billed" class="text-sm text-muted-foreground">This box is not billed here.</p>

    <template v-else-if="b">
      <p v-if="b.stale" class="text-xs text-muted-foreground" role="status" data-testid="billing-stale">
        <template v-if="b.unreachable">The control plane could not be reached. </template>
        Last read {{ readAt }}.
      </p>

      <!-- The box. -->
      <div v-if="b.box" class="space-y-3 rounded-xl border border-border bg-card px-4 py-4">
        <div class="flex flex-wrap items-center gap-3">
          <div class="min-w-0 flex-1">
            <div class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Box</div>
            <div class="text-base font-medium">{{ b.box.name }}</div>
          </div>
          <div class="text-sm">{{ money(b.box.price) }}</div>
          <Button
            v-if="b.links.change_size"
            as="a"
            variant="secondary"
            size="sm"
            :href="b.links.change_size"
            target="_blank"
            rel="noopener noreferrer"
          >
            Change size <ExternalLink class="size-3.5" aria-hidden="true" />
          </Button>
        </div>
        <dl class="grid grid-cols-3 gap-3 text-sm">
          <div>
            <dt class="text-muted-foreground">CPU</dt>
            <dd>{{ b.box.cpus }}</dd>
          </div>
          <div>
            <dt class="text-muted-foreground">Memory</dt>
            <dd>{{ b.box.memory_gb }} GB</dd>
          </div>
          <div>
            <dt class="text-muted-foreground">Disk</dt>
            <dd>{{ b.box.disk_gb }} GB</dd>
          </div>
        </dl>
      </div>

      <!-- Extras. -->
      <div class="space-y-2 rounded-xl border border-border bg-card px-4 py-4">
        <div class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Extras</div>
        <p v-if="!b.extras?.length" class="text-sm text-muted-foreground">No extras.</p>
        <ul v-else class="divide-y divide-border text-sm">
          <li v-for="(e, i) in b.extras ?? []" :key="i" class="flex items-center justify-between gap-3 py-2">
            <span class="min-w-0 wrap-anywhere">{{ e.name }}</span>
            <span class="shrink-0">{{ money(e.price) }}</span>
          </li>
        </ul>
      </div>

      <!-- Antler. -->
      <div class="space-y-3 rounded-xl border border-border bg-card px-4 py-4">
        <div class="flex flex-wrap items-center gap-3">
          <div class="min-w-0 flex-1">
            <div class="text-xs font-medium uppercase tracking-wide text-muted-foreground">Antler</div>
            <div class="text-base font-medium">{{ b.antler ? b.antler.name : "No plan" }}</div>
          </div>
          <div v-if="b.antler" class="text-sm">{{ money(b.antler.price) }}</div>
          <Button
            v-if="b.links.change_antler"
            as="a"
            :variant="b.antler ? 'secondary' : 'primary'"
            size="sm"
            :href="b.links.change_antler"
            target="_blank"
            rel="noopener noreferrer"
          >
            {{ b.antler ? "Change plan" : "Get Antler" }} <ExternalLink class="size-3.5" aria-hidden="true" />
          </Button>
        </div>
        <ul v-if="usage.length" class="space-y-3" aria-label="Antler use">
          <li v-for="r in usage" :key="r.label" class="space-y-1">
            <div class="flex items-baseline justify-between gap-3 text-sm">
              <span>{{ r.label }}</span>
              <span class="text-muted-foreground">
                {{ r.used }}% used<template v-if="r.opens"> · Opens again {{ r.opens }}</template>
              </span>
            </div>
            <div
              class="h-2 overflow-hidden rounded-full bg-muted"
              role="progressbar"
              :aria-label="r.label"
              aria-valuemin="0"
              aria-valuemax="100"
              :aria-valuenow="r.used"
            >
              <div class="h-full rounded-full bg-accent" :style="{ width: `${Math.min(100, r.used)}%` }" />
            </div>
          </li>
        </ul>
      </div>
    </template>
  </section>
</template>
