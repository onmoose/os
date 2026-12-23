<script setup lang="ts">
// The rows of a Menu or a ContextMenu. The two differ in which reka-ui item
// and separator they use, so the caller passes those in, and in the colour of the
// current row (`context`).
import type { Component } from "vue";
import { RouterLink } from "vue-router";
import { cn } from "@/lib/utils";
import {
  contextDangerClass,
  contextItemClass,
  menuDangerClass,
  menuItemClass,
  menuSeparatorClass,
  type MenuItem,
} from "./menu";

defineProps<{ items: MenuItem[]; itemComponent: Component; separatorComponent: Component; context?: boolean }>();
</script>

<template>
  <template v-for="(item, i) in items" :key="i">
    <component :is="separatorComponent" v-if="item.separator" :class="menuSeparatorClass" />
    <component
      :is="itemComponent"
      v-else
      :as-child="!!(item.to || item.href)"
      :disabled="item.disabled"
      :class="cn(
          menuItemClass,
          context && contextItemClass,
          item.danger && menuDangerClass,
          item.danger && context && contextDangerClass,
        )"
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
    </component>
  </template>
</template>
