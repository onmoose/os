<script setup lang="ts">
// The one on/off switch, on reka-ui. On is green (`switch`). It has no words of its own: give it an aria-label, or point a
// <label for> at its id. Attributes fall through to the button.
import { SwitchRoot, SwitchThumb } from "reka-ui";

const model = defineModel<boolean>({ required: true });
</script>

<template>
  <SwitchRoot
    :model-value="model"
    class="relative inline-flex h-6 w-10 shrink-0 cursor-pointer items-center rounded-full after:absolute after:-inset-y-1 after:inset-x-0 bg-foreground/15 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-selection disabled:cursor-default disabled:opacity-60 data-[state=checked]:bg-switch"
    @update:model-value="(on: boolean) => (model = on)"
  >
    <SwitchThumb
      class="pointer-events-none block size-5 translate-x-0.5 rounded-full bg-card shadow transition-transform duration-200 ease-spring motion-reduce:transition-none data-[state=checked]:translate-x-[1.125rem]"
    />
  </SwitchRoot>
</template>
