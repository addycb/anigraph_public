<template>
  <div class="collapsible-panel" :class="{ 'collapsible-panel--open': open }" :aria-hidden="!open">
    <div class="collapsible-panel__inner">
      <slot></slot>
    </div>
  </div>
</template>

<script setup lang="ts">
defineProps<{
  open: boolean;
}>();
</script>

<style scoped>
.collapsible-panel {
  display: grid;
  grid-template-rows: 0fr;
  opacity: 0;
  transition:
    grid-template-rows 0.32s cubic-bezier(0.4, 0, 0.2, 1),
    opacity 0.22s ease;
}

.collapsible-panel--open {
  grid-template-rows: 1fr;
  opacity: 1;
}

.collapsible-panel__inner {
  min-height: 0;
  overflow: hidden;
}
</style>
