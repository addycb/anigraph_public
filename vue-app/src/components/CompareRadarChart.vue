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
      <!-- Data polygons (one per dataset) -->
      <polygon
        v-for="(ds, dIdx) in chart.datasets"
        :key="`poly-${dIdx}`"
        :points="ds.polygon"
        :fill="ds.color"
        :fill-opacity="ds.dimmed ? 0.02 : 0.12"
        :stroke="ds.color"
        :stroke-width="strokeWidth"
        :opacity="ds.dimmed ? 0.15 : 0.85"
        stroke-linejoin="round"
        class="radar-polygon"
      />
      <!-- Data points (one set per dataset) -->
      <circle
        v-for="(pt, pIdx) in chart.allPoints"
        :key="`dp-${pIdx}`"
        :cx="pt.x"
        :cy="pt.y"
        :r="dotRadius"
        :fill="pt.color"
        stroke="var(--color-bg)"
        stroke-width="1.5"
        :opacity="pt.dimmed ? 0.15 : 1"
        class="radar-point"
      >
        <title>
          {{ pt.label }}: {{ pt.value >= 0 ? pt.axisPositive : pt.axisNegative || pt.axisPositive }} +{{
            Math.round(Math.abs(pt.value) * 100)
          }}%
        </title>
      </circle>
      <!-- Axis labels: outer = positive pole -->
      <text
        v-for="(lbl, i) in chart.labels"
        :key="`label-pos-${i}`"
        :x="lbl.labelX"
        :y="lbl.labelY"
        :text-anchor="lbl.labelX < chart.cx - 10 ? 'end' : lbl.labelX > chart.cx + 10 ? 'start' : 'middle'"
        :dominant-baseline="lbl.labelY < chart.cy - 10 ? 'auto' : lbl.labelY > chart.cy + 10 ? 'hanging' : 'middle'"
        class="radar-label"
        :style="{ fontSize: labelSize }"
      >
        {{ lbl.positiveLabel }}
      </text>
      <!-- Inner labels: negative pole -->
      <text
        v-for="(lbl, i) in chart.labels"
        :key="`label-neg-${i}`"
        :x="lbl.innerLabelX"
        :y="lbl.innerLabelY"
        :text-anchor="lbl.innerLabelX < chart.cx - 10 ? 'end' : lbl.innerLabelX > chart.cx + 10 ? 'start' : 'middle'"
        :dominant-baseline="
          lbl.innerLabelY < chart.cy - 10 ? 'auto' : lbl.innerLabelY > chart.cy + 10 ? 'hanging' : 'middle'
        "
        class="radar-label radar-label--neg"
      >
        {{ lbl.negativeLabel }}
      </text>
    </svg>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue';

interface Dataset {
  label: string;
  color: string;
  values: (number | null)[];
  dimmed?: boolean;
}

const props = withDefaults(
  defineProps<{
    axes: string[];
    datasets: Dataset[];
    maxRadius?: number;
    labelOffset?: number;
    maxWidth?: string;
    strokeWidth?: number;
    dotRadius?: number;
    labelSize?: string;
  }>(),
  {
    maxRadius: 120,
    labelOffset: 30,
    maxWidth: '500px',
    strokeWidth: 2,
    dotRadius: 4,
    labelSize: '10px',
  },
);

const viewBox = computed(() => {
  const pad = props.labelOffset + 40;
  return `-${pad} -${pad - 10} ${props.maxRadius * 2 + pad * 2} ${props.maxRadius * 2 + pad * 2 - 20}`;
});

const chart = computed(() => {
  const axisNames = props.axes;
  const n = axisNames.length;
  if (n < 3)
    return {
      polygon: '',
      datasets: [],
      allPoints: [],
      rings: [],
      spokes: [],
      neutralRing: '',
      labels: [],
      cx: props.maxRadius,
      cy: props.maxRadius,
    };

  const cx = props.maxRadius;
  const cy = props.maxRadius;
  const maxR = props.maxRadius;
  const angleStep = (2 * Math.PI) / n;
  const startAngle = -Math.PI / 2;

  // Labels
  const labels = axisNames.map((name, i) => {
    const angle = startAngle + i * angleStep;
    const parts = name.split(' - ');
    const innerR = maxR * 0.35;
    return {
      positiveLabel: parts[0] || name,
      negativeLabel: parts[1] || '',
      labelX: cx + (maxR + props.labelOffset) * Math.cos(angle),
      labelY: cy + (maxR + props.labelOffset) * Math.sin(angle),
      innerLabelX: cx + innerR * Math.cos(angle),
      innerLabelY: cy + innerR * Math.sin(angle),
    };
  });

  // Grid rings
  const rings = [0.25, 0.5, 0.75, 1.0].map(pct => {
    const r = pct * maxR;
    return Array.from({ length: n }, (_, i) => {
      const angle = startAngle + i * angleStep;
      return `${cx + r * Math.cos(angle)},${cy + r * Math.sin(angle)}`;
    }).join(' ');
  });

  // Spokes
  const spokes = Array.from({ length: n }, (_, i) => {
    const angle = startAngle + i * angleStep;
    return { x2: cx + maxR * Math.cos(angle), y2: cy + maxR * Math.sin(angle) };
  });

  // Neutral ring
  const neutralR = 0.5 * maxR;
  const neutralRing = Array.from({ length: n }, (_, i) => {
    const angle = startAngle + i * angleStep;
    return `${cx + neutralR * Math.cos(angle)},${cy + neutralR * Math.sin(angle)}`;
  }).join(' ');

  // Datasets — skip null values (axis not present for this anime)
  const allPoints: Array<{
    x: number;
    y: number;
    color: string;
    label: string;
    axisPositive: string;
    axisNegative: string;
    value: number;
    dimmed: boolean;
  }> = [];
  const datasets = props.datasets.map(ds => {
    const polyPoints: Array<{ x: number; y: number }> = [];
    ds.values.forEach((value, i) => {
      if (value === null) return;
      const angle = startAngle + i * angleStep;
      const normalized = (value + 1) / 2;
      const r = normalized * maxR;
      const x = cx + r * Math.cos(angle);
      const y = cy + r * Math.sin(angle);
      allPoints.push({
        x,
        y,
        color: ds.color,
        label: ds.label,
        axisPositive: labels[i]?.positiveLabel || axisNames[i],
        axisNegative: labels[i]?.negativeLabel || '',
        value,
        dimmed: !!ds.dimmed,
      });
      polyPoints.push({ x, y });
    });
    return {
      polygon: polyPoints.map(p => `${p.x},${p.y}`).join(' '),
      color: ds.color,
      dimmed: !!ds.dimmed,
    };
  });

  return { datasets, allPoints, rings, spokes, neutralRing, labels, cx, cy };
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

.radar-polygon,
.radar-point {
  transition:
    opacity 0.2s ease,
    fill-opacity 0.2s ease;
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
  font-size: 8px;
  opacity: 0.5;
}

@media (max-width: 600px) {
  .radar-chart-container {
    overflow: visible;
    padding: 0 16px;
  }
}
</style>
