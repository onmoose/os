<script setup lang="ts">
// The frame of every screen before sign-in (login, recovery, first setup): the
// wallpaper, the wordmark and one column of white cards (AuthCard.vue). Text
// that sits right on the wallpaper stays in `foreground` (DESIGN.md # Colour).
import Heading from "@/components/ui/Heading.vue";
import Wallpaper from "@/components/Wallpaper.vue";
</script>

<template>
  <Wallpaper />
  <main class="relative mx-auto flex min-h-full w-full max-w-[26rem] flex-col justify-center px-4 py-10">
    <Heading :level="1" class="mb-8 text-center">moose</Heading>
    <slot />
  </main>
</template>
