<script setup lang="ts">
// Files — a top-level destination because "files are first-class" (DASHBOARD.md
// # global navigation). The in-dashboard file browser over the user's use-case
// folders and ~/Shared/ is specced in FILES.md. None of it is built yet: the
// brain has no /api/v1/files/* handlers, and host-agent has no /v1/files/* ops.
// So this is a deliberate stub until that slice lands.
import { FolderOpen } from "lucide-vue-next";
import Card from "@/components/ui/Card.vue";
</script>

<template>
  <Card class="mx-auto mt-8 flex w-full max-w-md flex-col items-center gap-3 px-6 py-12 text-center">
    <FolderOpen class="size-10" aria-hidden="true" />
    <p class="text-lg font-bold">Files is coming soon.</p>
    <p class="max-w-sm text-sm text-muted-foreground">
      Your Photos, Documents, and shared folders will live here once the file
      browser ships.
    </p>
  </Card>
</template>
