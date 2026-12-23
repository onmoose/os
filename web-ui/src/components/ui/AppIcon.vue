<script setup lang="ts">
// An app's icon in the rounded square, at any size: set the size with a class
// (48px without one). The corner is 26.19% of the width. Today's catalog icons
// are not full-bleed, so the icon sits centred on white at about 64%. With no
// icon, or one that fails to load, it shows the app's glyph.
import { computed, ref, useAttrs, watch } from "vue";
import AppGlyph from "@/components/AppGlyph.vue";
import { cn } from "@/lib/utils";

defineOptions({ inheritAttrs: false });
const props = defineProps<{
  url?: string | null;
  glyph?: string | null;
  // name is the app's name, for the alt text. Leave it out when the name is
  // written right next to the icon and the icon is decoration.
  name?: string;
}>();

const broken = ref(false);
watch(
  () => props.url,
  () => (broken.value = false),
);

const attrs = useAttrs();
const classes = computed(() =>
  cn(
    "grid size-12 shrink-0 place-items-center overflow-hidden bg-card text-muted-foreground ring-1 ring-border ring-inset",
    attrs.class as string,
    "rounded-[26.19%]",
  ),
);
</script>

<template>
  <span v-bind="$attrs" :class="classes">
    <img
      v-if="url && !broken"
      :src="url"
      :alt="name ? `${name} icon` : ''"
      class="size-[64.29%] object-contain"
      loading="lazy"
      @error="broken = true"
    />
    <AppGlyph v-else :name="glyph" class="size-1/2" />
  </span>
</template>
