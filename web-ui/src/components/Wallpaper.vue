<script setup lang="ts">
// The wallpaper behind Home (DESIGN.md # Layout): soft colour fields from the
// wall tokens that drift very slowly. Only `transform` is animated, so the
// browser does not repaint the gradients. With reduced motion they stand still.
</script>

<template>
  <div class="wall pointer-events-none fixed inset-0 overflow-hidden bg-wall-4" aria-hidden="true">
    <i class="blob b1"></i>
    <i class="blob b2"></i>
    <i class="blob b3"></i>
    <i class="blob b4"></i>
    <i class="blob b5"></i>
    <i class="blob b6"></i>
    <div class="shade absolute inset-0"></div>
  </div>
</template>

<style scoped>
.blob {
  position: absolute;
  width: 90vmax;
  height: 90vmax;
  border-radius: 50%;
  background: radial-gradient(
    circle,
    var(--c) 0%,
    color-mix(in srgb, var(--c) 60%, transparent) 32%,
    transparent 68%
  );
}
.b1 { --c: var(--color-wall-1); left: -35vmax; top: -40vmax; --to: translate(9vmax, 6vmax) scale(1.1); --time: 70s; }
.b2 { --c: var(--color-wall-2); left: calc(55vw - 45vmax); top: calc(55vh - 45vmax); --to: translate(-10vmax, 5vmax) scale(0.92); --time: 84s; }
.b3 { --c: var(--color-wall-1); right: -45vmax; top: -30vmax; --to: translate(-7vmax, 9vmax) scale(1.08); --time: 76s; }
.b4 { --c: var(--color-wall-3); left: -38vmax; bottom: -42vmax; --to: translate(11vmax, -6vmax) scale(1.12); --time: 90s; }
.b5 { --c: var(--color-wall-2); right: -40vmax; bottom: -48vmax; --to: translate(-9vmax, -7vmax) scale(0.94); --time: 80s; }
.b6 { --c: var(--color-wall-4); left: calc(58vw - 35vmax); top: -45vmax; width: 70vmax; height: 70vmax; --to: translate(-8vmax, 4vmax); --time: 66s; }
.shade {
  background: linear-gradient(to top, color-mix(in srgb, var(--color-foreground) 14%, transparent), transparent 35%);
}
@media (prefers-reduced-motion: no-preference) {
  .blob {
    will-change: transform;
    animation: drift var(--time) ease-in-out infinite alternate;
  }
}
@keyframes drift {
  to {
    transform: var(--to);
  }
}
</style>
