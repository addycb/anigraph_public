<template>
  <svg class="mini-op-grid-eye" viewBox="0 0 100 68" xmlns="http://www.w3.org/2000/svg">
    <!-- 13 cols x 9 rows dot grid. Circles for halftone feel. -->
    <!-- Symmetric eye: pointed corners, wide iris, bold pupil -->
    <!-- Row 0 -->
    <circle cx="3.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="11.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="19.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="27.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="35.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.1" />
    <circle cx="43.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="51.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.18" />
    <circle cx="59.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="67.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.1" />
    <circle cx="75.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="83.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="91.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="99.5" cy="3.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <!-- Row 1: lid hint -->
    <circle cx="3.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="11.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="19.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="27.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.4" />
    <circle cx="35.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="43.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="51.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="59.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="67.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="75.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.4" />
    <circle cx="83.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="91.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="99.5" cy="11.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <!-- Row 2: upper lid + inside -->
    <circle cx="3.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="11.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="19.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="27.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.55" />
    <circle cx="35.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <circle cx="43.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.25" />
    <circle cx="51.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.45" />
    <circle cx="59.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.25" />
    <circle cx="67.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <circle cx="75.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.55" />
    <circle cx="83.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="91.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="99.5" cy="19.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <!-- Row 3: iris upper -->
    <circle cx="3.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <circle cx="11.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.5" />
    <circle cx="19.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="27.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.04" />
    <circle cx="35.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.35" />
    <circle cx="43.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="51.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="59.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="67.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.35" />
    <circle cx="75.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.04" />
    <circle cx="83.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="91.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.5" />
    <circle cx="99.5" cy="27.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <!-- Row 4: center - pupil -->
    <circle cx="3.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.12" />
    <circle cx="11.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="19.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.1" />
    <circle cx="27.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.04" />
    <circle cx="35.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.5" />
    <circle cx="43.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.8" />
    <circle cx="51.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.9" />
    <circle cx="59.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.8" />
    <circle cx="67.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.5" />
    <circle cx="75.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.04" />
    <circle cx="83.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.1" />
    <circle cx="91.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="99.5" cy="35.5" r="2.8" fill="var(--color-primary)" opacity="0.12" />
    <!-- Row 5: iris lower (mirror row 3) -->
    <circle cx="3.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <circle cx="11.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.5" />
    <circle cx="19.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="27.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.04" />
    <circle cx="35.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.35" />
    <circle cx="43.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="51.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="59.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="67.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.35" />
    <circle cx="75.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.04" />
    <circle cx="83.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="91.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.5" />
    <circle cx="99.5" cy="43.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <!-- Row 6: lower lid (mirror row 2) -->
    <circle cx="3.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="11.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="19.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="27.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.55" />
    <circle cx="35.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <circle cx="43.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.25" />
    <circle cx="51.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.45" />
    <circle cx="59.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.25" />
    <circle cx="67.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.08" />
    <circle cx="75.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.55" />
    <circle cx="83.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="91.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.2" />
    <circle cx="99.5" cy="51.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <!-- Row 7: lid fade (mirror row 1) -->
    <circle cx="3.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="11.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="19.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="27.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.4" />
    <circle cx="35.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="43.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="51.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="59.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.7" />
    <circle cx="67.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.6" />
    <circle cx="75.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.4" />
    <circle cx="83.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="91.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="99.5" cy="59.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <!-- Row 8 -->
    <circle cx="3.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="11.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="19.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="27.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="35.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.1" />
    <circle cx="43.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="51.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.18" />
    <circle cx="59.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.15" />
    <circle cx="67.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.1" />
    <circle cx="75.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.06" />
    <circle cx="83.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="91.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
    <circle cx="99.5" cy="67.5" r="2.8" fill="var(--color-primary)" opacity="0.05" />
  </svg>
</template>
