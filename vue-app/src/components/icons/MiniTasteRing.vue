<template>
  <svg viewBox="0 0 80 80" class="mini-taste-ring">
    <circle cx="40" cy="40" r="32" fill="none" stroke="var(--color-primary-faint)" stroke-width="3" />
    <circle
      cx="40"
      cy="40"
      r="32"
      fill="none"
      stroke="var(--color-primary)"
      stroke-width="3"
      stroke-linecap="round"
      :stroke-dasharray="`${0.75 * 2 * Math.PI * 32} ${2 * Math.PI * 32}`"
      transform="rotate(-90 40 40)"
    />
  </svg>
</template>
