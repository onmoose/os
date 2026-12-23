<script setup lang="ts">
// The one checkbox. Wrap it in a <label> with its words.
const model = defineModel<boolean>({ required: true });
</script>

<template>
  <input
    v-model="model"
    type="checkbox"
    class="size-[1.125rem] shrink-0 cursor-pointer accent-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection disabled:cursor-default disabled:opacity-60"
  />
</template>
