<template>
  <v-expansion-panels
    v-if="studioComparativeStats && anime.averageScore"
    id="studio-context"
    v-model="panelOpen"
    class="studio-context-section"
  >
    <v-expansion-panel>
      <v-expansion-panel-title>
        <div class="d-flex align-center justify-space-between w-100">
          <div class="d-flex align-center">
            <v-avatar v-if="studioStats?.imageUrl" size="36" rounded="lg" class="mr-3">
              <v-img :src="studioStats.imageUrl || undefined" :alt="studioComparativeStats.studioName || undefined" />
            </v-avatar>
            <v-avatar v-else size="36" color="primary" rounded="lg" class="mr-3">
              <v-icon size="22" color="white">mdi-domain</v-icon>
            </v-avatar>
            <div>
              <span class="text-h6">
                <RouterLink
                  :to="`/studio/${encodeURIComponent(studioComparativeStats.studioName || '')}`"
                  class="text-decoration-none studio-link"
                  @click.stop
                  @mouseenter.once="
                    prefetchRoute(`/studio/${encodeURIComponent(studioComparativeStats.studioName || '')}`)
                  "
                  @focus.once.capture="
                    prefetchRoute(`/studio/${encodeURIComponent(studioComparativeStats.studioName || '')}`)
                  "
                >
                  {{ studioComparativeStats.studioName }}
                </RouterLink>
              </span>
              <span class="text-caption text-medium-emphasis ml-2"
                >How this entry performs within the studio catalog</span
              >
            </div>
          </div>
          <div class="d-flex align-center" @click.stop>
            <v-tooltip
              :text="studioYearType === 'season' ? 'Switch to Year Only' : 'Switch to Season Breakdown'"
              location="top"
            >
              <template v-slot:activator="{ props }">
                <v-btn
                  v-bind="props"
                  :icon="studioYearType === 'season' ? 'mdi-calendar' : 'mdi-calendar-clock'"
                  size="small"
                  variant="text"
                  class="context-toggle-btn"
                  @click="toggleStudioYearType"
                />
              </template>
            </v-tooltip>
          </div>
        </div>
      </v-expansion-panel-title>
      <v-expansion-panel-text>
        <!-- Loading State -->
        <div v-if="loadingStudioStats" class="text-center py-8">
          <v-progress-circular indeterminate color="primary" size="48" />
          <p class="text-caption mt-3">Loading studio data...</p>
        </div>

        <!-- Studio Stats Content -->
        <div v-else>
          <!-- Key Stats Grid -->
          <v-row class="mb-4">
            <v-col cols="6" sm="3">
              <div class="stat-box">
                <div class="stat-value">
                  #{{ studioComparativeStats.overallRank }}
                  <span class="stat-total">/ {{ studioComparativeStats.totalWithScores }}</span>
                </div>
                <div class="stat-label">Overall Rank</div>
              </div>
            </v-col>
            <v-col cols="6" sm="3">
              <div class="stat-box">
                <div class="stat-value">
                  {{ anime.averageScore }}
                </div>
                <div class="stat-label">Score (avg: {{ studioComparativeStats.avgScore }})</div>
              </div>
            </v-col>
            <v-col v-if="studioComparativeStats.yearRank > 0" cols="6" sm="3">
              <div class="stat-box">
                <div class="stat-value">
                  #{{ studioComparativeStats.yearRank }}
                  <span class="stat-total">/ {{ studioComparativeStats.yearTotal }}</span>
                </div>
                <div class="stat-label">
                  <span v-if="anime.season">{{ formatSeason(anime.season) }}</span> {{ anime.seasonYear }} Rank
                </div>
              </div>
            </v-col>
            <v-col v-if="studioComparativeStats.formatRank > 0" cols="6" sm="3">
              <div class="stat-box">
                <div class="stat-value">
                  #{{ studioComparativeStats.formatRank }}
                  <span class="stat-total">/ {{ studioComparativeStats.formatTotal }}</span>
                </div>
                <div class="stat-label">{{ formatAnimeFormat(anime.format) }} Rank</div>
              </div>
            </v-col>
          </v-row>

          <!-- Genre Performance -->
          <div v-if="studioComparativeStats.genreStats.length > 0" class="mb-4">
            <h4 class="text-subtitle-2 text-medium-emphasis mb-2">
              Best and worst-performing genres for this studio
              <span v-if="selectedStudioGenre" class="text-caption ml-2">(click again to clear)</span>
            </h4>
            <div class="d-flex flex-wrap gap-2">
              <v-tooltip
                v-for="genreStat in studioComparativeStats.genreStats"
                :key="genreStat.genre"
                text="Click to filter timeline"
                location="top"
              >
                <template v-slot:activator="{ props }">
                  <v-chip
                    v-bind="props"
                    size="small"
                    :color="
                      selectedStudioGenre === genreStat.genre ? 'primary' : genreStat.diff >= 0 ? 'success' : 'error'
                    "
                    :variant="selectedStudioGenre === genreStat.genre ? 'flat' : 'tonal'"
                    class="cursor-pointer genre-chip"
                    @click="selectedStudioGenre = selectedStudioGenre === genreStat.genre ? null : genreStat.genre"
                  >
                    {{ genreStat.genre }}: #{{ genreStat.rank }}/{{ genreStat.total }}
                  </v-chip>
                </template>
              </v-tooltip>
            </div>
          </div>

          <!-- Timeline Chart -->
          <div v-if="selectedStudioGenre && filteredTimelineProductions.length === 0" class="timeline-chart-section">
            <div class="d-flex align-center justify-space-between mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-0">
                Recent Production Timeline ({{ selectedStudioGenre }} only)
              </h4>
              <v-tooltip :text="showCurrentAnimeOnStudioChart ? 'Hide This Anime' : 'Show This Anime'" location="top">
                <template v-slot:activator="{ props }">
                  <v-btn
                    v-bind="props"
                    :icon="showCurrentAnimeOnStudioChart ? 'mdi-eye' : 'mdi-eye-off'"
                    size="x-small"
                    variant="text"
                    @click="showCurrentAnimeOnStudioChart = !showCurrentAnimeOnStudioChart"
                  />
                </template>
              </v-tooltip>
            </div>
            <p class="text-caption text-center py-4">No {{ selectedStudioGenre }} productions in timeline</p>
          </div>
          <div
            v-else-if="
              timelineChartPoints.length > 0 ||
              (!showCurrentAnimeOnStudioChart && filteredTimelineProductions.length > 0)
            "
            class="timeline-chart-section"
          >
            <div class="d-flex align-center justify-space-between mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-0">
                Studio score timeline - {{ studioYearType === 'season' ? 'by season' : 'by year' }}
                <span v-if="selectedStudioGenre" class="text-caption ml-2"> ({{ selectedStudioGenre }} only) </span>
              </h4>
              <v-tooltip :text="showCurrentAnimeOnStudioChart ? 'Hide This Anime' : 'Show This Anime'" location="top">
                <template v-slot:activator="{ props }">
                  <v-btn
                    v-bind="props"
                    :icon="showCurrentAnimeOnStudioChart ? 'mdi-eye' : 'mdi-eye-off'"
                    size="x-small"
                    variant="text"
                    @click="showCurrentAnimeOnStudioChart = !showCurrentAnimeOnStudioChart"
                  />
                </template>
              </v-tooltip>
            </div>
            <div class="timeline-chart-container">
              <svg class="timeline-chart-svg" viewBox="0 0 640 280" preserveAspectRatio="xMidYMid meet">
                <!-- Grid lines -->
                <line
                  v-for="i in 5"
                  :key="`grid-${i}`"
                  :x1="60"
                  :y1="30 + (i - 1) * 45"
                  :x2="600"
                  :y2="30 + (i - 1) * 45"
                  stroke="var(--color-primary-faint)"
                  stroke-width="1"
                />

                <!-- Y-axis labels (scores) -->
                <text
                  v-for="i in 5"
                  :key="`ylabel-${i}`"
                  :x="50"
                  :y="35 + (i - 1) * 45"
                  class="chart-label"
                  text-anchor="end"
                >
                  {{ 100 - (i - 1) * 25 }}
                </text>

                <!-- Line path -->
                <path
                  :d="timelineChartPath"
                  fill="none"
                  stroke="var(--color-primary-border-focus)"
                  stroke-width="2"
                  stroke-linecap="round"
                  stroke-linejoin="round"
                />

                <!-- Data points -->
                <circle
                  v-for="(point, index) in timelineChartPoints"
                  :key="`point-${index}`"
                  :cx="point.x"
                  :cy="point.y"
                  :r="point.isCurrentAnime ? 8 : 4"
                  :fill="point.isCurrentAnime ? 'var(--color-primary)' : getScoreColor(point.score)"
                  :class="{
                    'current-anime-point': point.isCurrentAnime,
                    'timeline-point': !point.isCurrentAnime,
                    'aggregated-point': point.isAggregated && studioYearType === 'year',
                  }"
                  :stroke="
                    point.isCurrentAnime
                      ? 'var(--color-accent)'
                      : point.isAggregated && studioYearType === 'year'
                        ? '#ffc107'
                        : 'none'
                  "
                  :stroke-width="point.isCurrentAnime ? 2 : point.isAggregated && studioYearType === 'year' ? 2 : 0"
                  :style="{ cursor: point.isCurrentAnime ? 'default' : 'pointer' }"
                  @click="
                    !point.isCurrentAnime &&
                    (studioYearType === 'year'
                      ? handleYearNodeClick(point)
                      : point.anilistId && router.push(`/anime/${encodeURIComponent(point.anilistId)}`))
                  "
                  @mouseenter="!point.isCurrentAnime && !point.isAggregated && handleTimelinePointHover(point, $event)"
                  @mouseleave="hoveredTimelinePoint = null"
                >
                  <title v-if="point.isAggregated && point.animeList">
                    {{ point.animeList.length }} productions (avg: {{ Math.round(point.score) }}%)
                  </title>
                </circle>

                <!-- X-axis labels (years or seasons) -->
                <text
                  v-for="(point, index) in timelineChartPoints"
                  v-show="shouldShowTimelineYear(Number(index))"
                  :key="`xlabel-${index}`"
                  :x="point.x"
                  y="245"
                  class="chart-label chart-label-year"
                  text-anchor="middle"
                >
                  {{ point.label || point.year }}
                </text>

                <!-- Label for current anime -->
                <text
                  v-if="timelineChartPoints.find((p: any) => p.isCurrentAnime)"
                  :x="timelineChartPoints.find((p: any) => p.isCurrentAnime)?.x"
                  :y="(timelineChartPoints.find((p: any) => p.isCurrentAnime)?.y || 0) - 15"
                  class="current-anime-label"
                  text-anchor="middle"
                >
                  This anime
                </text>
              </svg>
            </div>

            <!-- Hover Preview for Timeline Points -->
            <transition name="fade">
              <div
                v-if="hoveredTimelinePoint"
                class="anime-hover-preview timeline-hover-preview"
                :style="{
                  left: hoveredTimelinePoint.x + 'px',
                  top: hoveredTimelinePoint.y + 'px',
                }"
              >
                <AnimePreviewCard :anime="hoveredTimelinePoint.point" />
              </div>
            </transition>

            <!-- Year Aggregation Overlay -->
            <transition name="fade">
              <div v-if="selectedYearData" class="year-overlay-backdrop" @click="closeYearOverlay"></div>
            </transition>

            <transition name="slide-up">
              <v-card v-if="selectedYearData" class="year-info-overlay" elevation="16">
                <v-btn
                  icon="mdi-close"
                  class="overlay-close-btn"
                  size="small"
                  variant="flat"
                  color="primary"
                  @click="closeYearOverlay"
                />

                <v-card-title class="text-h6 pa-3">
                  {{ selectedYearData.label }} Productions
                  <span class="text-caption ml-2">({{ selectedYearData.anime.length }} anime)</span>
                </v-card-title>

                <v-card-text class="pa-3">
                  <v-row>
                    <v-col v-for="item in selectedYearData.anime" :key="item.anilistId" cols="6" sm="4" md="3">
                      <AnimeCard
                        :anime="{
                          anilistId: item.anilistId,
                          title: item.title,
                          coverImage: item.coverImage,
                          averageScore: item.averageScore,
                          season: item.season,
                          seasonYear: item.seasonYear,
                        }"
                        :show-season="true"
                        :show-year="false"
                        :disable-hover="true"
                      />
                    </v-col>
                  </v-row>
                </v-card-text>
              </v-card>
            </transition>
          </div>
        </div>
      </v-expansion-panel-text>
    </v-expansion-panel>
  </v-expansion-panels>
</template>

<script setup lang="ts">
import { useRouter, RouterLink } from 'vue-router';
import { prefetchRoute } from '~/router';
import { formatSeason, formatAnimeFormat } from '~/utils/formatters';
import { useStudioTimeline } from '~/composables/useStudioTimeline';
import { ref, computed, watch } from 'vue';
import type { AnimeSummary } from '~/types/entities';

const props = defineProps<{
  anime: AnimeSummary;
  startOpen?: boolean;
}>();

const router = useRouter();

const panelOpen = ref<number | undefined>(props.startOpen ? 0 : undefined);
const animeRef = computed(() => props.anime);

watch(
  () => props.startOpen,
  open => {
    panelOpen.value = open ? 0 : undefined;
  },
);

const {
  studioYearType,
  selectedStudioGenre,
  showCurrentAnimeOnStudioChart,
  selectedYearData,
  hoveredTimelinePoint,
  studioStats,
  loadingStudioStats,
  studioComparativeStats,
  filteredTimelineProductions,
  timelineChartPoints,
  timelineChartPath,
  handleYearNodeClick,
  closeYearOverlay,
  handleTimelinePointHover,
  getScoreColor,
  shouldShowTimelineYear,
  toggleStudioYearType,
} = useStudioTimeline(animeRef);
</script>

<style scoped>
.studio-context-section {
  scroll-margin-top: 128px;
}

.studio-link {
  color: var(--color-primary);
  transition: color 0.2s ease;
}

.studio-link:hover {
  color: var(--color-accent);
  text-decoration: underline !important;
}

.stat-box {
  background: var(--color-primary-faint);
  border-radius: var(--radius-md);
  padding: 12px;
  text-align: center;
  border: 1px solid var(--color-primary-medium);
  transition: all 0.3s ease;
}

.stat-box:hover {
  background: var(--color-primary-muted);
  border-color: var(--color-primary-strong);
  transform: translateY(-2px);
}

.stat-value {
  font-size: 1.5rem;
  font-weight: 700;
  color: var(--color-primary);
  line-height: 1;
  margin-bottom: 4px;
}

.stat-total {
  font-size: 0.875rem;
  font-weight: 400;
  color: var(--color-text-muted);
}

.stat-label {
  font-size: 0.75rem;
  color: var(--color-text-muted);
  text-transform: uppercase;
  letter-spacing: 0.5px;
}

.genre-chip {
  transition:
    transform 0.2s ease,
    box-shadow 0.2s ease;
}

.genre-chip:hover {
  transform: translateY(-2px);
  box-shadow: var(--shadow-xs);
}

.cursor-pointer {
  cursor: pointer;
}

.gap-2 {
  gap: 8px;
}

.context-toggle-btn {
  transition: all 0.3s ease;
  opacity: 0.8;
}

.context-toggle-btn:hover {
  opacity: 1;
  transform: scale(1.1);
}

.timeline-chart-section {
  position: relative;
  background: rgba(var(--color-bg-rgb), 0.5);
  border-radius: 12px;
  padding: 16px;
  border: 1px solid var(--color-primary-muted);
}

.timeline-chart-container {
  position: relative;
  width: 100%;
  padding: 8px 0;
}

.timeline-chart-svg {
  width: 100%;
  height: auto;
  overflow: visible;
}

.anime-hover-preview {
  position: absolute;
  z-index: 30;
  pointer-events: none;
  transform: translate(0, -50%);
}

.chart-label {
  fill: var(--color-text-muted);
  font-size: 12px;
  font-family:
    system-ui,
    -apple-system,
    sans-serif;
}

.chart-label-year {
  font-size: 11px;
  font-weight: 500;
  fill: var(--color-text-muted);
}

.timeline-point {
  cursor: pointer;
  transition: all 0.3s ease;
  filter: drop-shadow(0 2px 4px rgba(var(--color-bg-rgb), 0.4));
}

.timeline-point:hover {
  r: 6;
  filter: drop-shadow(0 3px 6px rgba(var(--color-bg-rgb), 0.5));
}

.current-anime-point {
  cursor: default;
  filter: drop-shadow(0 0 8px var(--color-primary-border-accent));
}

.current-anime-label {
  fill: var(--color-primary);
  font-size: 12px;
  font-weight: 600;
  font-family:
    system-ui,
    -apple-system,
    sans-serif;
  pointer-events: none;
}

.aggregated-point {
  cursor: pointer;
  filter: drop-shadow(0 0 6px rgba(var(--color-primary-rgb), 0.6));
  transition: all 0.3s ease;
}

.aggregated-point:hover {
  r: 6;
  filter: drop-shadow(0 0 10px rgba(var(--color-primary-rgb), 0.8));
}

/* Year Aggregation Overlay */
.year-overlay-backdrop {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  background: rgba(var(--color-bg-rgb), 0.8);
  backdrop-filter: blur(4px);
  z-index: 100;
  border-radius: 12px;
}

.year-info-overlay {
  position: absolute;
  inset: 0;
  margin: auto;
  z-index: 101;
  width: 90%;
  max-width: 800px;
  max-height: 80%;
  height: fit-content;
  display: flex;
  flex-direction: column;
  border-radius: 12px;
  background: rgb(var(--v-theme-surface));
}

.year-info-overlay .v-card-title {
  flex-shrink: 0;
}

.year-info-overlay .v-card-text {
  overflow-y: auto;
  flex: 1;
  min-height: 0;
}

.overlay-close-btn {
  position: absolute;
  top: 8px;
  right: 8px;
  z-index: 10;
}

/* Transitions */
.fade-enter-active,
.fade-leave-active {
  transition: opacity 0.3s ease;
}

.fade-enter-from,
.fade-leave-to {
  opacity: 0;
}

.slide-up-enter-active,
.slide-up-leave-active {
  transition: all 0.3s ease;
}

.slide-up-enter-from {
  opacity: 0;
  transform: translateY(5%);
}

.slide-up-leave-to {
  opacity: 0;
  transform: translateY(-5%);
}

@media (max-width: 600px) {
  .stat-value {
    font-size: 1.25rem;
  }

  .stat-box {
    padding: 8px;
  }

  .timeline-chart-svg {
    height: 200px;
  }

  .year-info-overlay {
    width: 95%;
    max-height: 80%;
  }
}
</style>
