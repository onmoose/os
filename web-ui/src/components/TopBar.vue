<script setup lang="ts">
// The top bar (DASHBOARD.md # the top bar) is the whole navigation. It floats
// over the page: on the left one pill (App Store on Home, Home everywhere else),
// in the middle an empty slot a view can teleport into (the Store's search
// field), and on the right the notifications bell, live resources and the
// avatar. The bar itself lets clicks pass through; only its controls take them.
// Sign-out is not here yet. The storage pill waits for a capacity endpoint.
import { computed } from "vue";
import { RouterLink, useRoute } from "vue-router";
import { FolderOpen, House, LayoutGrid, Settings } from "lucide-vue-next";
import { useAuth } from "../auth";
import NotificationBell from "../NotificationBell.vue";
import LiveResources from "../LiveResources.vue";
import IconButton from "./ui/IconButton.vue";
import Menu from "./ui/Menu.vue";
import type { MenuItem } from "./ui/menu";

const { currentUser } = useAuth();
const route = useRoute();

const pill = computed(() =>
  route.name === "home"
    ? { to: "/store", label: "App Store", icon: LayoutGrid }
    : { to: "/", label: "Home", icon: House },
);

const menuItems: MenuItem[] = [
  { label: "Files", to: "/files", icon: FolderOpen },
  { label: "Settings", to: "/settings", icon: Settings },
];

const initial = computed(() => (currentUser.value?.display_name ?? "?").charAt(0).toUpperCase());
</script>

<template>
  <header
    class="pointer-events-none absolute inset-x-0 top-0 z-30 grid grid-cols-[1fr_minmax(0,480px)_1fr] items-center gap-2 p-4 sm:p-6"
  >
    <nav class="flex justify-start">
      <RouterLink
        :to="pill.to"
        class="pointer-events-auto flex h-12 items-center gap-3 rounded-full bg-glass px-4 font-medium whitespace-nowrap text-muted-foreground backdrop-blur-xl transition duration-200 ease-spring hover:bg-glass-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection active:scale-97 motion-reduce:transition-none max-sm:w-12 max-sm:justify-center max-sm:px-0"
      >
        <component :is="pill.icon" class="size-[1.125rem] shrink-0" aria-hidden="true" />
        <span class="max-sm:sr-only">{{ pill.label }}</span>
      </RouterLink>
    </nav>

    <!-- A view teleports into this. It is always here while signed in. -->
    <div id="topbar-center" class="flex h-12 min-w-0 items-center justify-center *:pointer-events-auto"></div>

    <div class="flex justify-end gap-2">
      <NotificationBell />
      <LiveResources />
      <Menu :items="menuItems">
        <template #trigger>
          <IconButton
            :label="currentUser?.display_name ?? 'Account'"
            class="pointer-events-auto bg-accent font-bold text-accent-foreground hover:bg-accent-hover"
          >
            {{ initial }}
          </IconButton>
        </template>
        <template #header>
          <div class="px-3 pt-2 pb-2.5">
            <div class="font-bold">{{ currentUser?.display_name }}</div>
            <div class="text-[0.8125rem] text-muted-foreground capitalize">{{ currentUser?.role }}</div>
          </div>
        </template>
      </Menu>
    </div>
  </header>
</template>
