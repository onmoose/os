<script setup lang="ts">
// The first view of an optional email or AI step when the user has no saved
// account (INSTALL_STEPS.md # 4): two choices, "Not now" picked in advance
// and "Set up email" (or "Set up an AI service"), which opens the service
// grid on Continue. Under them, one quiet line. When the manifest gains a
// `recommends.without` sentence (step 4), it goes here.
import Radio from "@/components/ui/Radio.vue";
import { choiceLabelClass } from "@/components/ui/choice";
import { ArrowRight } from "lucide-vue-next";

defineProps<{ label: string; setupLabel: string }>();
const choice = defineModel<"later" | "setup">({ required: true });
</script>

<template>
  <div class="space-y-3">
    <fieldset :aria-label="label" class="space-y-2">
      <label
        v-for="opt in (['later', 'setup'] as const)"
        :key="opt"
        :class="[choiceLabelClass, 'text-sm']"
      >
        <Radio name="optional-offer" :value="opt" :checked="choice === opt" @change="choice = opt" />
        <span v-if="opt === 'later'">Not now</span>
        <span v-else class="inline-flex items-center gap-1.5">{{ setupLabel }} <ArrowRight class="size-4" aria-hidden="true" /></span>
      </label>
    </fieldset>
    <p class="text-sm text-muted-foreground">You can set it up later in the app's settings.</p>
  </div>
</template>
