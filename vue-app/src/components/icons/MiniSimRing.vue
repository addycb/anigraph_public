<template>
  <svg viewBox="0 0 48 48" class="mini-ring-svg">
    <circle cx="24" cy="24" r="18" fill="none" stroke="var(--color-primary-faint)" stroke-width="3" />
    <circle
      cx="24"
      cy="24"
      r="18"
      fill="none"
      stroke="var(--color-primary)"
      stroke-width="3"
      stroke-linecap="round"
      :stroke-dasharray="`${0.93 * 2 * Math.PI * 18} ${2 * Math.PI * 18}`"
      transform="rotate(-90 24 24)"
    />
  </svg>
</template>
