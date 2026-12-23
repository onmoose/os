<script setup lang="ts">
// The small Open button on a Store card or row, for an app the user can open.
// It shows while the pointer is on the card, and on keyboard focus. The parent
// is a `group` and sets the place. It sits beside the card's link, not in it,
// because a link cannot hold another link. While hidden it takes no taps, so
// on a touch screen a tap opens the app page, which has its own Open.
import Button from "@/components/ui/Button.vue";

defineProps<{ name: string; url: string }>();
</script>

<template>
  <Button
    as="a"
    variant="secondary"
    size="sm"
    :href="url"
    target="_blank"
    rel="noopener"
    :aria-label="`Open ${name}`"
    class="pointer-events-none absolute min-w-16 bg-card font-bold opacity-0 transition-opacity duration-150 group-hover:pointer-events-auto group-hover:opacity-100 hover:bg-tag focus-visible:pointer-events-auto focus-visible:opacity-100"
  >
    Open
  </Button>
</template>
