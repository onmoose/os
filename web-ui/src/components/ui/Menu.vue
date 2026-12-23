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
import { RouterLink } from "vue-router";
import { cn } from "@/lib/utils";
import { menuContentClass, menuDangerClass, menuItemClass, menuSeparatorClass, type MenuItem } from "./menu";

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
        <template v-for="(item, i) in items" :key="i">
          <DropdownMenuSeparator v-if="item.separator" :class="menuSeparatorClass" />
          <DropdownMenuItem
            v-else
            :as-child="!!(item.to || item.href)"
            :class="cn(menuItemClass, item.danger && menuDangerClass)"
            @select="item.action?.()"
          >
            <component :is="item.to ? RouterLink : 'a'" v-if="item.to || item.href" :to="item.to" :href="item.href">
              <component :is="item.icon" v-if="item.icon" class="size-4 shrink-0" aria-hidden="true" />
              {{ item.label }}
            </component>
            <template v-else>
              <component :is="item.icon" v-if="item.icon" class="size-4 shrink-0" aria-hidden="true" />
              {{ item.label }}
            </template>
          </DropdownMenuItem>
        </template>
      </DropdownMenuContent>
    </DropdownMenuPortal>
  </DropdownMenuRoot>
</template>
