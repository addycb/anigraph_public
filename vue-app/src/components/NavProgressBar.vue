<template>
  <Transition name="nav-progress-fade">
    <div v-if="visible" class="nav-progress" role="progressbar" aria-label="Loading page">
      <div class="nav-progress__bar" :style="{ transform: `scaleX(${progress})` }"></div>
    </div>
  </Transition>
</template>

<script setup lang="ts">
import { useNavProgress } from '@/composables/useNavProgress';

const { visible, progress } = useNavProgress();
</script>

<style scoped>
.nav-progress {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  height: 3px;
  z-index: 11000; /* above app bar and login alert */
  pointer-events: none;
}

.nav-progress__bar {
  height: 100%;
  width: 100%;
  transform-origin: left center;
  background: linear-gradient(90deg, var(--color-primary), var(--color-accent));
  box-shadow: 0 0 8px rgba(var(--color-primary-rgb), 0.6);
  transition: transform 0.24s ease;
}

.nav-progress-fade-leave-active {
  transition: opacity 0.3s ease;
}

.nav-progress-fade-leave-to {
  opacity: 0;
}
</style>
