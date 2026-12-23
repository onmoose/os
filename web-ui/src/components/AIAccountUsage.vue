<script setup lang="ts">
// The footer of an AI service card: how many apps use the account, with their
// names, each linking to that app's settings page. The same on every card.
import { RouterLink } from "vue-router";

defineProps<{ usedBy?: { instance_id: string; name: string }[] | null }>();
</script>

<template>
  <div class="text-left text-xs text-muted-foreground">
    <template v-if="usedBy?.length">
      Used by {{ usedBy.length }} {{ usedBy.length === 1 ? "app" : "apps" }}:
      <template v-for="(app, i) in usedBy" :key="app.instance_id">
        <RouterLink :to="`/settings/apps/${app.instance_id}`" class="text-accent hover:underline">{{ app.name }}</RouterLink
        ><template v-if="i < usedBy.length - 1">, </template>
      </template>
    </template>
    <template v-else>No app uses it yet</template>
  </div>
</template>
