<script setup lang="ts">
// Settings → About: what moose is. The versions this box runs, and its
// updates, are on Settings → System (#488), so there is one version display,
// not two.
import Card from "@/components/ui/Card.vue";
import Heading from "@/components/ui/Heading.vue";
import { RouterLink } from "vue-router";
</script>

<template>
  <section class="space-y-4">
    <Heading>About</Heading>
    <Card class="space-y-2 p-5">
      <p class="text-base font-medium">moose</p>
      <p class="text-sm text-muted-foreground">
        A home-server OS for people who want to own their data without becoming sysadmins.
      </p>
      <RouterLink to="/settings/system" class="block w-fit py-1.5 text-sm text-link hover:underline">
        Version and updates →
      </RouterLink>
      <a
        href="https://github.com/onmoose/os"
        target="_blank"
        rel="noopener noreferrer"
        class="block w-fit py-1.5 text-sm text-link hover:underline"
      >
        Project on GitHub →
      </a>
    </Card>
  </section>
</template>
