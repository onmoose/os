<script setup lang="ts">
// A right-click (and long-press) menu on reka-ui, with the same items and look
// as Menu. The default slot is the area that opens it (one element). When
// `disabled`, the browser keeps its own menu.
import {
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuPortal,
  ContextMenuRoot,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "reka-ui";
import MenuItems from "./MenuItems.vue";
import { menuContentClass, type MenuItem } from "./menu";

defineProps<{ items: MenuItem[]; disabled?: boolean }>();
</script>

<template>
  <ContextMenuRoot>
    <ContextMenuTrigger as-child :disabled="disabled">
      <slot />
    </ContextMenuTrigger>
    <ContextMenuPortal>
      <!-- prioritize-position keeps the menu on a narrow screen when it fits on
           neither side of the finger. -->
      <ContextMenuContent :class="menuContentClass" prioritize-position :collision-padding="8">
        <slot name="header" />
        <MenuItems :items="items" :item-component="ContextMenuItem" :separator-component="ContextMenuSeparator" context />
      </ContextMenuContent>
    </ContextMenuPortal>
  </ContextMenuRoot>
</template>
