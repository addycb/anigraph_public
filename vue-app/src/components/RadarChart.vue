<template>
  <div class="radar-chart-container" :style="{ maxWidth: maxWidth }">
    <svg :viewBox="viewBox" class="radar-chart-svg">
      <!-- Grid rings -->
      <polygon
        v-for="(ring, i) in chart.rings"
        :key="`ring-${i}`"
        :points="ring"
        fill="none"
        :stroke="i === chart.rings.length - 1 ? 'var(--color-primary)' : 'var(--color-primary-faint)'"
        :stroke-width="i === chart.rings.length - 1 ? 1.5 : 1"
        :opacity="i === chart.rings.length - 1 ? 0.35 : 1"
      />
      <!-- Neutral ring (center = 0) -->
      <polygon
        :points="chart.neutralRing"
        fill="none"
        stroke="var(--color-text-muted)"
        stroke-width="1"
        stroke-dasharray="3,3"
        opacity="0.4"
      />
      <!-- Spokes -->
      <line
        v-for="(spoke, i) in chart.spokes"
        :key="`spoke-${i}`"
        :x1="chart.cx"
        :y1="chart.cy"
        :x2="spoke.x2"
        :y2="spoke.y2"
        stroke="var(--color-primary-faint)"
        stroke-width="1"
      />
      <!-- Data polygon -->
      <polygon
        :points="chart.polygon"
        fill="var(--color-primary-faint)"
        stroke="var(--color-primary)"
        :stroke-width="strokeWidth"
        opacity="0.7"
        stroke-linejoin="round"
      />
      <!-- Data points -->
      <circle
        v-for="(point, i) in chart.points"
        :key="`dp-${i}`"
        :cx="point.x"
        :cy="point.y"
        :r="dotRadius"
        fill="var(--color-primary)"
        stroke="var(--color-bg)"
        stroke-width="1.5"
      >
        <title v-if="showTooltips">
          {{ point.value >= 0 ? point.positiveLabel : point.negativeLabel || point.positiveLabel }} +{{
            Math.round(Math.abs(point.value) * 100)
          }}%
        </title>
      </circle>
      <!-- Axis labels: outer = positive pole -->
      <text
        v-for="(point, i) in chart.points"
        v-if="showLabels"
        :key="`label-pos-${i}`"
        :x="point.labelX"
        :y="point.labelY"
        :text-anchor="point.labelX < chart.cx - 10 ? 'end' : point.labelX > chart.cx + 10 ? 'start' : 'middle'"
        :dominant-baseline="point.labelY < chart.cy - 10 ? 'auto' : point.labelY > chart.cy + 10 ? 'hanging' : 'middle'"
        class="radar-label"
        :style="{ fontSize: labelSize }"
      >
        {{ point.positiveLabel }}
      </text>
      <!-- Inner labels: negative pole -->
      <text
        v-for="(point, i) in chart.points"
        v-if="showLabels && showNegativeLabels"
        :key="`label-neg-${i}`"
        :x="point.innerLabelX"
        :y="point.innerLabelY"
        :text-anchor="
          point.innerLabelX < chart.cx - 10 ? 'end' : point.innerLabelX > chart.cx + 10 ? 'start' : 'middle'
        "
        :dominant-baseline="
          point.innerLabelY < chart.cy - 10 ? 'auto' : point.innerLabelY > chart.cy + 10 ? 'hanging' : 'middle'
        "
        class="radar-label radar-label--neg"
        :style="{ fontSize: negativeLabelSize }"
      >
        {{ point.negativeLabel }}
      </text>
    </svg>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue';

interface Axis {
  name: string;
  value: number;
}

const props = withDefaults(
  defineProps<{
    axes: Axis[];
    maxRadius?: number;
    labelOffset?: number;
    showLabels?: boolean;
    showNegativeLabels?: boolean;
    showTooltips?: boolean;
    maxWidth?: string;
    strokeWidth?: number;
    dotRadius?: number;
    labelSize?: string;
    negativeLabelSize?: string;
  }>(),
  {
    maxRadius: 120,
    labelOffset: 30,
    showLabels: true,
    showNegativeLabels: true,
    showTooltips: true,
    maxWidth: '450px',
    strokeWidth: 2,
    dotRadius: 4,
    labelSize: '10px',
    negativeLabelSize: '8px',
  },
);

const viewBox = computed(() => {
  const pad = props.labelOffset + 40;
  return `-${pad} -${pad - 10} ${props.maxRadius * 2 + pad * 2} ${props.maxRadius * 2 + pad * 2 - 20}`;
});

const chart = computed(() => {
  const axes = props.axes;
  if (axes.length < 3)
    return {
      polygon: '',
      points: [],
      rings: [],
      spokes: [],
      neutralRing: '',
      cx: props.maxRadius,
      cy: props.maxRadius,
    };

  const cx = props.maxRadius;
  const cy = props.maxRadius;
  const maxR = props.maxRadius;
  const n = axes.length;
  const angleStep = (2 * Math.PI) / n;
  const startAngle = -Math.PI / 2;

  const points = axes.map((axis, i) => {
    const angle = startAngle + i * angleStep;
    const parts = axis.name.split(' - ');
    const normalized = (axis.value + 1) / 2;
    const r = normalized * maxR;
    const innerR = maxR * 0.35;
    return {
      x: cx + r * Math.cos(angle),
      y: cy + r * Math.sin(angle),
      labelX: cx + (maxR + props.labelOffset) * Math.cos(angle),
      labelY: cy + (maxR + props.labelOffset) * Math.sin(angle),
      innerLabelX: cx + innerR * Math.cos(angle),
      innerLabelY: cy + innerR * Math.sin(angle),
      positiveLabel: parts[0] || axis.name,
      negativeLabel: parts[1] || '',
      value: axis.value,
    };
  });

  const polygon = points.map(p => `${p.x},${p.y}`).join(' ');

  const rings = [0.25, 0.5, 0.75, 1.0].map(pct => {
    const r = pct * maxR;
    return Array.from({ length: n }, (_, i) => {
      const angle = startAngle + i * angleStep;
      return `${cx + r * Math.cos(angle)},${cy + r * Math.sin(angle)}`;
    }).join(' ');
  });

  const spokes = Array.from({ length: n }, (_, i) => {
    const angle = startAngle + i * angleStep;
    return {
      x2: cx + maxR * Math.cos(angle),
      y2: cy + maxR * Math.sin(angle),
    };
  });

  const neutralR = 0.5 * maxR;
  const neutralRing = Array.from({ length: n }, (_, i) => {
    const angle = startAngle + i * angleStep;
    return `${cx + neutralR * Math.cos(angle)},${cy + neutralR * Math.sin(angle)}`;
  }).join(' ');

  return { polygon, points, rings, spokes, neutralRing, cx, cy };
});
</script>

<style scoped>
.radar-chart-container {
  margin: 0 auto;
  overflow: visible;
}

.radar-chart-svg {
  width: 100%;
  height: auto;
  overflow: visible;
}

.radar-label {
  fill: var(--color-text);
  font-family:
    system-ui,
    -apple-system,
    sans-serif;
  font-weight: 700;
  text-transform: capitalize;
}

.radar-label--neg {
  opacity: 0.72;
}

@media (max-width: 600px) {
  .radar-chart-container {
    overflow: visible;
    padding: 0 16px;
  }
}
</style>
