<script setup lang="ts">
// LiveResources is the fourth locked top-bar element (DASHBOARD.md # the top
// bar; LOCAL_ANALYTICS.md # Real-time system resources): a button next to the
// avatar menu that opens a compact panel of live CPU / RAM / network / disk-IO
// gauges. Available to every signed-in user — host-level state isn't per-user
// data.
//
// Opening the panel opens the SSE stream; closing it closes the stream. That is
// the UI half of the "only while watching, zero idle cost" contract: the brain
// ref-counts subscribers and stops polling host-agent when the last disconnects
// (BRAIN_UI_PROTOCOL.md:177). The first frame after a (re)connect carries null
// rate fields (no prior sample to diff) — we render those as "—" until the
// second sample arrives ~1s later (BRAIN_UI_PROTOCOL.md:179).
import { ref, computed, watch, onMounted, onUnmounted } from "vue";
import { Activity, ChevronDown } from "lucide-vue-next";
import { api, type SystemStorage, type DiskSpace } from "./api";
import IconButton from "./components/ui/IconButton.vue";

interface NetRate {
  iface: string;
  rx_bps: number | null;
  tx_bps: number | null;
}
interface DiskRate {
  dev: string;
  read_bps: number | null;
  write_bps: number | null;
}
interface Sample {
  cpu_pct: number | null;
  load: [number, number, number];
  mem: { used_bytes: number; total_bytes: number; available_bytes: number };
  net: NetRate[];
  disk: DiskRate[];
  uptime_s: number;
}

const row = "flex items-baseline justify-between gap-2";
const track = "mt-1 h-[5px] overflow-hidden rounded-full bg-tag";
const fill = "h-full rounded-full bg-accent transition-[width] duration-500 motion-reduce:transition-none";

const open = ref(false);
const root = ref<HTMLElement | null>(null);
const sample = ref<Sample | null>(null);
// Disk fullness is a separate concern from the live gauges: it doesn't change at
// the 1 Hz cadence of CPU/RAM, so it's a one-time poll on panel open (mirroring
// how the install-plan dialog reads free bytes), not part of the SSE stream.
const storage = ref<SystemStorage | null>(null);
const storageOpen = ref(false); // per-disk detail collapsed by default

let es: EventSource | null = null;

async function connect() {
  if (es) return;
  // EventSource bypasses the api.ts fetch wrapper; write the full path and pass
  // the session cookie (withCredentials), exactly as useEvents.ts does.
  es = new EventSource("/api/v1/system/live", { withCredentials: true });
  es.addEventListener("sample", (e) => {
    sample.value = JSON.parse((e as MessageEvent).data) as Sample;
  });
  // One-time Storage poll. Guard the assignment on es so a fetch that resolves
  // after the panel closed (disconnect cleared es) doesn't leave stale bars.
  try {
    const s = await api.get<SystemStorage>("/system/storage");
    if (es) storage.value = s;
  } catch {
    // Leave the Storage section hidden on a fetch error rather than showing
    // a misleading empty disk — same posture as the brain's fail-open zeros.
  }
}

function disconnect() {
  es?.close();
  es = null;
  sample.value = null; // forget the last frame so reopening starts clean
  storage.value = null;
  storageOpen.value = false;
}

function toggle() {
  open.value = !open.value;
}

watch(open, (isOpen) => (isOpen ? connect() : disconnect()));
// Safety net: if the component unmounts while the panel is open, close the
// stream so the brain's poller ref-count drops.
onUnmounted(disconnect);

// Click-outside closes the panel (and, via the watcher, the stream).
function onDocClick(e: MouseEvent) {
  if (open.value && root.value && !root.value.contains(e.target as Node)) {
    open.value = false;
  }
}
onMounted(() => document.addEventListener("click", onDocClick));
onUnmounted(() => document.removeEventListener("click", onDocClick));

// --- formatting: wire units are SI bytes; the UI humanizes (LOCAL_ANALYTICS) ---

function humanBytes(b: number): string {
  const tib = 1024 ** 4;
  const gib = 1024 ** 3;
  const mib = 1024 ** 2;
  if (b >= tib) return `${(b / tib).toFixed(1)} TiB`;
  if (b >= gib) return `${(b / gib).toFixed(1)} GiB`;
  if (b >= mib) return `${(b / mib).toFixed(0)} MiB`;
  return `${(b / 1024).toFixed(0)} KiB`;
}

function humanRate(bps: number | null): string {
  if (bps == null) return "—";
  if (bps >= 1024 * 1024) return `${(bps / 1024 / 1024).toFixed(1)} MB/s`;
  if (bps >= 1024) return `${(bps / 1024).toFixed(0)} KB/s`;
  return `${bps} B/s`;
}

function pct(v: number | null): string {
  return v == null ? "—" : `${Math.round(v)}%`;
}

function humanUptime(s: number): string {
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  return `${m}m`;
}

// Hoisted out of the template: an inline `.map` closure over `sample.load`
// defeats the `v-else` null-narrowing of `sample` (vue-tsc flags it), and
// `noUncheckedIndexedAccess` makes the tuple index possibly-undefined. The
// early null guard here narrows cleanly and iterating `s.load` drops the index.
const loadLine = computed(() => {
  const s = sample.value;
  if (!s) return "";
  const labels = ["1m", "5m", "15m"];
  return s.load.map((v, i) => `${labels[i] ?? ""} ${v.toFixed(2)}`).join("  ");
});

const cpuBar = computed(() => (sample.value?.cpu_pct == null ? 0 : Math.min(100, sample.value.cpu_pct)));
const memBar = computed(() => {
  const m = sample.value?.mem;
  if (!m || m.total_bytes === 0) return 0;
  return Math.min(100, (m.used_bytes / m.total_bytes) * 100);
});

// Storage: the collapsed bar is the aggregate across every reported volume
// (used = Σtotal − Σfree); expanding shows one bar per disk.
const disks = computed<DiskSpace[]>(() => storage.value?.disks ?? []);
const storageTotal = computed(() => disks.value.reduce((s, d) => s + d.total_bytes, 0));
const storageUsed = computed(() => storageTotal.value - disks.value.reduce((s, d) => s + d.free_bytes, 0));
const storageBar = computed(() => (storageTotal.value === 0 ? 0 : Math.min(100, (storageUsed.value / storageTotal.value) * 100)));
function diskBar(d: DiskSpace): number {
  return d.total_bytes === 0 ? 0 : Math.min(100, ((d.total_bytes - d.free_bytes) / d.total_bytes) * 100);
}
</script>

<template>
  <!-- Under sm the panel hangs from the whole top bar, so it fits the screen. -->
  <div ref="root" class="pointer-events-auto sm:relative">
    <IconButton label="System resources" :aria-expanded="open" @click="toggle">
      <Activity class="size-5 text-foreground/30" aria-hidden="true" />
    </IconButton>

    <div
      v-if="open"
      class="absolute top-[4.5rem] right-4 left-4 max-h-[calc(100dvh-7rem)] overflow-y-auto rounded-3xl border border-border bg-glass-strong p-5 pt-4 shadow-pop backdrop-blur-2xl motion-safe:animate-menu sm:top-full sm:right-0 sm:left-auto sm:mt-2 sm:w-80"
    >
      <strong class="mb-3 block text-lg">System</strong>

      <p v-if="!sample" class="py-4 text-center text-sm text-muted-foreground">Connecting…</p>

      <div v-else class="space-y-3 text-sm tabular-nums">
        <div>
          <div :class="row"><span class="text-muted-foreground">CPU</span><span>{{ pct(sample.cpu_pct) }}</span></div>
          <div :class="track"><div :class="fill" :style="{ width: cpuBar + '%' }"></div></div>
        </div>

        <div>
          <div :class="row">
            <span class="text-muted-foreground">Memory</span>
            <span>{{ humanBytes(sample.mem.used_bytes) }} / {{ humanBytes(sample.mem.total_bytes) }}</span>
          </div>
          <div :class="track"><div :class="fill" :style="{ width: memBar + '%' }"></div></div>
        </div>

        <div v-if="disks.length">
          <button class="flex w-full cursor-pointer items-center gap-1.5 text-left" :aria-expanded="storageOpen" @click.stop="storageOpen = !storageOpen">
            <span class="text-muted-foreground">Storage</span>
            <span class="ml-auto">{{ humanBytes(storageUsed) }} / {{ humanBytes(storageTotal) }}</span>
            <ChevronDown class="size-3.5 text-muted-foreground transition-transform motion-reduce:transition-none" :class="storageOpen && 'rotate-180'" />
          </button>
          <div :class="track"><div :class="fill" :style="{ width: storageBar + '%' }"></div></div>

          <div v-if="storageOpen" class="mt-2 space-y-2 pl-2">
            <div v-for="d in disks" :key="d.label">
              <div :class="row">
                <span class="text-muted-foreground">{{ d.label }}</span>
                <span>{{ humanBytes(d.free_bytes) }} free of {{ humanBytes(d.total_bytes) }}</span>
              </div>
              <div :class="track"><div :class="fill" :style="{ width: diskBar(d) + '%' }"></div></div>
            </div>
          </div>
        </div>

        <div v-if="sample.net.length">
          <div class="mb-0.5 font-bold">Network</div>
          <div v-for="n in sample.net" :key="n.iface" class="flex items-baseline gap-2">
            <span class="min-w-0 flex-1 truncate text-muted-foreground">{{ n.iface }}</span>
            <span>↓ {{ humanRate(n.rx_bps) }}</span>
            <span>↑ {{ humanRate(n.tx_bps) }}</span>
          </div>
        </div>

        <div v-if="sample.disk.length">
          <div class="mb-0.5 font-bold">Disk</div>
          <div v-for="d in sample.disk" :key="d.dev" class="flex items-baseline gap-2">
            <span class="min-w-0 flex-1 truncate text-muted-foreground">{{ d.dev }}</span>
            <span>R {{ humanRate(d.read_bps) }}</span>
            <span>W {{ humanRate(d.write_bps) }}</span>
          </div>
        </div>

        <div class="flex justify-between gap-2 border-t border-border pt-2 text-xs text-muted-foreground">
          <span>load {{ loadLine }}</span>
          <span class="shrink-0">up {{ humanUptime(sample.uptime_s) }}</span>
        </div>
      </div>
    </div>
  </div>
</template>
