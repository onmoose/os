<script setup lang="ts">
// A drop-down menu on reka-ui. The `trigger` slot is the button that opens it
// (one element; give it its own label). `header` sits above the items.
import {
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuPortal,
  DropdownMenuRoot,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "reka-ui";
import MenuItems from "./MenuItems.vue";
import { menuContentClass, type MenuItem } from "./menu";

withDefaults(defineProps<{ items: MenuItem[]; align?: "start" | "center" | "end"; disabled?: boolean }>(), {
  align: "end",
});
</script>

<template>
  <DropdownMenuRoot>
    <DropdownMenuTrigger as-child :disabled="disabled">
      <slot name="trigger" />
    </DropdownMenuTrigger>
    <DropdownMenuPortal>
      <DropdownMenuContent :align="align" :side-offset="6" :class="menuContentClass">
        <slot name="header" />
        <MenuItems :items="items" :item-component="DropdownMenuItem" :separator-component="DropdownMenuSeparator" />
      </DropdownMenuContent>
    </DropdownMenuPortal>
  </DropdownMenuRoot>
</template>
