<script setup lang="ts">
// The link back to the page above, at the top of a page.
import { RouterLink, type RouteLocationRaw } from "vue-router";
import { ArrowLeft } from "lucide-vue-next";
import Button from "./Button.vue";

defineProps<{ to: RouteLocationRaw }>();
</script>

<template>
  <Button :as="RouterLink" :to="to" variant="ghost" size="sm" class="-ml-3 self-start text-muted-foreground">
    <ArrowLeft class="size-4" aria-hidden="true" />
    <slot />
  </Button>
</template>
