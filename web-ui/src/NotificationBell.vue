<script setup lang="ts">
// NotificationBell is the dashboard-chrome bell (NOTIFICATIONS.md # Surfaces):
// an unread-count badge plus a click-to-open dropdown inbox — reverse-chron,
// severity-colored, grouped unread/read, with relative time, an action link
// to the notification's route, and per-row dismiss. Live updates ride the global SSE channel via useEvents
// (wired in Dashboard.vue), which invalidates the queries this composable owns.
import { ref, computed, onMounted, onUnmounted } from "vue";
import { useRouter } from "vue-router";
import { X } from "lucide-vue-next";
import DesignIcon from "./components/ui/DesignIcon.vue";
import IconButton from "./components/ui/IconButton.vue";
import { useNotifications } from "./useNotifications";
import { relativeTime } from "./utils";
import type { Notification } from "./api";

const { list, unreadCount, markRead, markAllRead, dismiss } = useNotifications();

const open = ref(false);
const root = ref<HTMLElement | null>(null);

const notifications = computed(() => list.data.value?.notifications ?? []);
const badge = computed(() => unreadCount.data.value?.count ?? 0);
// Two groups, unread first; the list is already newest-first per group.
const groups = computed(() =>
  [
    { label: "Unread", items: notifications.value.filter((n) => !n.read) },
    { label: "Earlier", items: notifications.value.filter((n) => n.read) },
  ].filter((g) => g.items.length > 0),
);

const dotClass: Record<string, string> = {
  info: "bg-info",
  warning: "bg-warning",
  error: "bg-destructive",
  critical: "bg-destructive",
};

function toggle() {
  open.value = !open.value;
}

const router = useRouter();

function onRowClick(n: Notification) {
  if (!n.read) markRead.mutate(n.id);
}

// The action opens the notification's route (an app's settings page, the
// Storage page, ...), marks it read and closes the dropdown.
function onAction(n: Notification) {
  if (!n.read) markRead.mutate(n.id);
  open.value = false;
  if (n.action_route) router.push(n.action_route);
}

// Click-outside closes the dropdown (no modal — the bell waits to be looked at).
function onDocClick(e: MouseEvent) {
  if (open.value && root.value && !root.value.contains(e.target as Node)) {
    open.value = false;
  }
}
onMounted(() => document.addEventListener("click", onDocClick));
onUnmounted(() => document.removeEventListener("click", onDocClick));
</script>

<template>
  <!-- Under sm the panel hangs from the whole top bar, so it fits the screen. -->
  <div ref="root" class="pointer-events-auto sm:relative">
    <IconButton label="Notifications" :count="badge" :aria-expanded="open" @click="toggle">
      <DesignIcon name="bell" class="h-[1.3125rem] w-5 text-foreground/30" />
    </IconButton>

    <div
      v-if="open"
      class="absolute top-[4.5rem] right-4 left-4 flex max-h-[min(28rem,calc(100dvh-7rem))] flex-col overflow-hidden rounded-3xl border border-border bg-glass-strong shadow-pop backdrop-blur-2xl motion-safe:animate-menu sm:top-full sm:right-0 sm:left-auto sm:mt-2 sm:w-96"
    >
      <div class="flex shrink-0 items-center justify-between gap-3 px-5 pt-4 pb-3">
        <strong class="text-lg">Notifications</strong>
        <button v-if="badge > 0" class="cursor-pointer text-[0.8125rem] font-medium text-link hover:underline" @click="markAllRead.mutate()">
          Mark all read
        </button>
      </div>

      <div class="min-h-0 overflow-y-auto px-2 pb-2">
        <p v-if="list.isLoading.value" class="py-6 text-center text-sm text-muted-foreground">Loading…</p>
        <p v-else-if="notifications.length === 0" class="py-6 text-center text-sm text-muted-foreground">You're all caught up.</p>

        <template v-else>
          <div v-for="g in groups" :key="g.label">
            <div class="px-3 pt-2 pb-1 text-[0.8125rem] font-medium text-muted-foreground">{{ g.label }}</div>
            <!-- An unread row has a quiet resting fill; the bold summary and the
                 coloured severity dot carry the rest of the signal. -->
            <div
              v-for="n in g.items"
              :key="n.id"
              class="mb-0.5 flex cursor-pointer items-start gap-3 rounded-2xl px-3 py-2.5 focus-visible:outline-2 focus-visible:outline-selection"
              :class="n.read ? 'hover:bg-muted' : 'bg-muted hover:bg-tag'"
              role="button"
              tabindex="0"
              @click="onRowClick(n)"
              @keydown.enter="onRowClick(n)"
              @keydown.space.prevent="onRowClick(n)"
            >
              <span class="mt-1.5 size-2 shrink-0 rounded-full" :class="dotClass[n.severity] ?? 'bg-muted-foreground'"></span>
              <div class="min-w-0 flex-1">
                <div class="text-[0.9375rem]/5" :class="!n.read && 'font-bold'">{{ n.summary }}</div>
                <div v-if="n.body" class="mt-0.5 text-sm text-muted-foreground">{{ n.body }}</div>
                <div class="mt-1 flex items-center gap-2 text-xs text-muted-foreground">
                  <span>{{ relativeTime(n.ts) }}</span>
                  <span v-if="n.resolved_at" class="text-success">resolved</span>
                  <button
                    v-if="n.action_label && n.action_route"
                    type="button"
                    class="cursor-pointer font-medium text-link hover:underline"
                    @click.stop="onAction(n)"
                  >
                    {{ n.action_label }}
                  </button>
                </div>
              </div>
              <button
                class="shrink-0 cursor-pointer rounded-full p-1 text-muted-foreground hover:bg-muted hover:text-foreground"
                title="Dismiss"
                aria-label="Dismiss"
                @click.stop="dismiss.mutate(n.id)"
              >
                <X class="size-3.5" />
              </button>
            </div>
          </div>
        </template>
      </div>
    </div>
  </div>
</template>
