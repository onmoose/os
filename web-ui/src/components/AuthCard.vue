<script setup lang="ts">
// The white card of an auth screen. Pass as="form" for a form.
import Card from "@/components/ui/Card.vue";

withDefaults(defineProps<{ as?: string }>(), { as: "div" });
</script>

<template>
  <Card :as="as" class="flex flex-col gap-4 rounded-4xl p-6 sm:p-8">
    <slot />
  </Card>
</template>
