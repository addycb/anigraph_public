<template>
  <v-app>
    <AppBar clickable-title />

    <v-main>
      <!-- Loading State -->
      <v-container v-if="loading" class="text-center py-12">
        <v-progress-circular indeterminate color="primary" size="64" />
        <p class="text-h6 mt-4">Loading studio details...</p>
      </v-container>

      <!-- Error State -->
      <v-container v-else-if="error" class="text-center py-12">
        <v-icon size="64" color="error">mdi-alert-circle</v-icon>
        <p class="text-h6 mt-4">{{ error }}</p>
        <v-btn color="primary" class="mt-4" to="/"> Return Home </v-btn>
      </v-container>

      <!-- Main Content -->
      <v-container v-else-if="studio" fluid class="studio-detail-container">
        <!-- Sticky Jump Nav -->
        <transition name="nav-slide">
          <div v-if="showStickyNav" class="sticky-jump-nav">
            <div class="jump-nav-inner">
              <a href="#hero" class="jump-link" @click.prevent="scrollToSection('hero')">Overview</a>
              <a href="#works" class="jump-link" @click.prevent="scrollToSection('works')">Works</a>
              <a href="#analytics" class="jump-link" @click.prevent="scrollToSection('analytics')">Analytics</a>
            </div>
          </div>
        </transition>

        <!-- Scroll Sections -->
        <div class="scroll-sections">
          <!-- Section 1: Studio Hero -->
          <div id="hero" ref="heroRef">
            <StudioHero
              :studio="studio"
              :total-productions-count="totalProductionsCount"
              :total-main-count="totalMainCount"
              :total-supporting-count="totalSupportingCount"
              :overall-average-score="overallAverageScore"
              :show-all-wiki-links="showAllWikiLinks"
            />
          </div>

          <!-- Section 2: Works -->
          <div id="works" class="scroll-section">
            <!-- View and Sort Controls -->
            <ViewToolbar
              v-model:card-size="cardSize"
              v-model:sort-by="sortBy"
              v-model:year-markers-enabled="showYearMarkers"
              :sort-order="sortOrder"
              :sort-options="displaySortOptions"
              :show-sort="true"
              :show-year-markers="true"
              @toggle-sort-order="toggleSortOrder"
            >
              <template #left>
                <v-icon color="primary">mdi-timeline-clock</v-icon>
                <v-select
                  v-model="productionsSubTab"
                  :items="[
                    { title: 'All Productions', value: 'all' },
                    { title: 'Main Studio', value: 'main' },
                    { title: 'Supporting', value: 'supporting' },
                  ]"
                  variant="outlined"
                  density="compact"
                  hide-details
                  style="max-width: 200px"
                  class="timeline-select"
                />
                <v-chip v-if="productionsSubTab === 'all'" size="small" variant="flat" color="primary">
                  <span v-if="hasActiveFilters">{{ filteredProductionsCount }}/</span>{{ totalProductionsCount }}
                </v-chip>
                <v-chip v-else-if="productionsSubTab === 'main'" size="small" variant="flat" color="primary">
                  <span v-if="hasActiveFilters">{{ filteredMainCount }}/</span>{{ totalMainCount }}
                </v-chip>
                <v-chip v-else-if="productionsSubTab === 'supporting'" size="small" variant="flat" color="primary">
                  <span v-if="hasActiveFilters">{{ filteredSupportingCount }}/</span>{{ totalSupportingCount }}
                </v-chip>
                <!-- Format Filter -->
                <v-select
                  v-if="availableFormats.length > 1"
                  v-model="selectedFormat"
                  :items="[{ value: '', title: 'All Formats' }, ...availableFormats]"
                  item-value="value"
                  item-title="title"
                  variant="outlined"
                  density="compact"
                  hide-details
                  :disabled="!fullDataLoaded"
                  style="min-width: 150px; max-width: 200px"
                />
              </template>

              <template #after-sort>
                <!-- More Filters Button -->
                <v-btn variant="outlined" color="primary" density="compact" @click="showFilters = !showFilters">
                  <v-icon start>{{ showFilters ? 'mdi-chevron-up' : 'mdi-filter-plus' }}</v-icon>
                  More Filters
                </v-btn>

                <!-- Clear Filters Button -->
                <v-btn v-if="hasActiveFilters" variant="text" color="error" density="compact" @click="clearAllFilters">
                  <v-icon start>mdi-filter-remove</v-icon>
                  Clear
                </v-btn>
              </template>
            </ViewToolbar>

            <!-- Expandable Filters Panel -->
            <v-card v-show="showFilters" class="mb-4 mt-2">
              <v-card-text>
                <!-- Active Filters -->
                <ActiveFilters
                  :has-filters="hasActiveFilters"
                  :summary="`Showing ${activeFilteredCount} of ${activeTotalCount} productions`"
                  @clear-all="clearAllFilters"
                >
                  <v-chip
                    v-for="genre in selectedGenres"
                    :key="`sel-genre-${genre}`"
                    size="small"
                    closable
                    color="primary"
                    class="mr-1 mb-1"
                    @click:close="toggleGenreFilter(genre)"
                  >
                    {{ genre }}
                  </v-chip>
                  <v-chip
                    v-for="tag in selectedTags"
                    :key="`sel-tag-${tag}`"
                    size="small"
                    closable
                    color="secondary"
                    class="mr-1 mb-1"
                    @click:close="toggleTagFilter(tag)"
                  >
                    {{ tag }}
                  </v-chip>
                  <v-chip
                    v-if="selectedRatingsRange[0] > 0 || selectedRatingsRange[1] < 100"
                    size="small"
                    closable
                    color="warning"
                    class="mr-1 mb-1"
                    @click:close="
                      selectedRatingsRange = [0, 100];
                      displayRatingsRange = [0, 100];
                    "
                  >
                    <v-icon start size="small">mdi-star</v-icon>
                    {{ selectedRatingsRange[0] }}%-{{ selectedRatingsRange[1] }}%
                  </v-chip>
                  <v-chip
                    v-if="!includeUnratedAnime"
                    size="small"
                    closable
                    color="grey"
                    class="mr-1 mb-1"
                    @click:close="includeUnratedAnime = true"
                  >
                    Rated only
                  </v-chip>
                </ActiveFilters>

                <v-divider v-if="hasActiveFilters" class="my-3" />

                <!-- Top Genres -->
                <FilterSection
                  v-if="visibleGenreStats.length > 0"
                  :key="`genres-${productionsSubTab}`"
                  title="Top Genres"
                  :items="visibleGenreStats"
                  :selected-items="selectedGenres"
                  :filter-counts="filterCounts.genres"
                  :loading-counts="!fullDataLoaded"
                  :has-active-filters="hasActiveFilters"
                  :limit="8"
                  chip-size="small"
                  chip-variant="tonal"
                  selected-class="selected-genre-filter"
                  section-class="mb-4"
                  @toggle="toggleGenreFilter"
                />

                <!-- Top Tags -->
                <FilterSection
                  v-if="studio.tagStats && studio.tagStats.length > 0"
                  :key="`tags-${productionsSubTab}`"
                  title="Common Themes"
                  :items="studio.tagStats"
                  :selected-items="selectedTags"
                  :filter-counts="filterCounts.tags"
                  :loading-counts="!fullDataLoaded"
                  :has-active-filters="hasActiveFilters"
                  :limit="8"
                  chip-size="small"
                  chip-variant="tonal"
                  selected-class="selected-tag-filter"
                  section-class="mb-3"
                  @toggle="toggleTagFilter"
                />

                <!-- Rating Range -->
                <div class="mt-3">
                  <h4 class="text-subtitle-2 text-medium-emphasis mb-2">
                    <v-icon size="small" color="warning" class="mr-1">mdi-star</v-icon>
                    Rating
                  </h4>
                  <v-range-slider
                    v-model="displayRatingsRange"
                    :min="0"
                    :max="100"
                    :step="1"
                    thumb-label
                    color="warning"
                    hide-details
                    :disabled="!fullDataLoaded"
                    @end="onRatingsRangeEnd"
                  />
                  <div class="d-flex justify-space-between">
                    <span class="text-caption text-medium-emphasis">{{ displayRatingsRange[0] }}%</span>
                    <span class="text-caption text-medium-emphasis">{{ displayRatingsRange[1] }}%</span>
                  </div>
                  <v-checkbox
                    v-model="includeUnratedAnime"
                    label="Include unrated"
                    density="compact"
                    hide-details
                    color="warning"
                    :disabled="!fullDataLoaded"
                    class="mt-2"
                  />
                </div>
              </v-card-text>
            </v-card>

            <!-- Productions Grid -->
            <v-row>
              <template
                v-for="(item, idx) in activeProductions"
                :key="
                  item.isYearMarker
                    ? `year-${item.year}`
                    : item.isSpacer
                      ? `spacer-${idx}`
                      : item.anime?.anilistId || idx
                "
              >
                <!-- Spacer -->
                <v-col
                  v-if="item.isSpacer && showYearMarkers"
                  cols="12"
                  sm="6"
                  md="4"
                  :lg="cardColSize"
                  class="spacer-col"
                >
                  <YearCard spacer />
                </v-col>
                <!-- Year Marker -->
                <v-col
                  v-else-if="item.isYearMarker && showYearMarkers"
                  cols="12"
                  sm="6"
                  md="4"
                  :lg="cardColSize"
                  class="year-marker-col"
                >
                  <YearCard
                    :year="item.year"
                    :count="item.count"
                    count-label="production"
                    :continued="item.continued"
                  />
                </v-col>
                <!-- Production Card -->
                <v-col
                  v-else-if="!item.isSpacer && !item.isYearMarker && item.anime"
                  cols="12"
                  sm="6"
                  md="4"
                  :lg="cardColSize"
                >
                  <AnimeCard
                    :anime="item.anime"
                    :show-season="true"
                    :show-year="!showYearMarkers || sortBy !== 'year'"
                  />
                </v-col>
              </template>
            </v-row>

            <!-- Pagination -->
            <v-row class="mt-4">
              <v-col cols="12" class="d-flex justify-center">
                <v-pagination v-model="currentPage" :length="totalPages" :total-visible="paginationVisible" />
              </v-col>
            </v-row>
          </div>

          <!-- Section 3: Analytics -->
          <v-expansion-panels id="analytics" v-model="analyticsOpen" class="scroll-section">
            <v-expansion-panel>
              <v-expansion-panel-title>
                <div class="d-flex align-center">
                  <v-icon start color="primary">mdi-chart-line</v-icon>
                  <span class="text-h6">Analytics</span>
                </div>
              </v-expansion-panel-title>
              <v-expansion-panel-text>
                <!-- Statistics Cards -->
                <v-row class="mb-6">
                  <v-col cols="12" sm="6" md="4">
                    <v-card class="stat-card">
                      <v-card-text class="text-center pa-6">
                        <v-icon size="48" color="warning" class="mb-3">mdi-star</v-icon>
                        <div class="text-h3 font-weight-bold mb-2">
                          {{ overallAverageScore > 0 ? parseFloat(overallAverageScore.toFixed(1)) : 'N/A' }}
                        </div>
                        <div class="text-subtitle-1 text-medium-emphasis">Average Score</div>
                        <div class="text-caption text-medium-emphasis mt-1">
                          Across {{ totalProductionsCount }} productions
                        </div>
                      </v-card-text>
                    </v-card>
                  </v-col>
                  <v-col cols="12" sm="6" md="4">
                    <v-card class="stat-card">
                      <v-card-text class="text-center pa-6">
                        <v-icon size="48" color="primary" class="mb-3">mdi-television-classic</v-icon>
                        <div class="text-h3 font-weight-bold mb-2">{{ totalProductionsCount }}</div>
                        <div class="text-subtitle-1 text-medium-emphasis">Total Productions</div>
                        <div class="text-caption text-medium-emphasis mt-1">
                          Main: {{ totalMainCount }} &bull; Supporting: {{ totalSupportingCount }}
                        </div>
                      </v-card-text>
                    </v-card>
                  </v-col>
                  <v-col cols="12" sm="6" md="4">
                    <v-card class="stat-card">
                      <v-card-text class="text-center pa-6">
                        <v-icon size="48" color="success" class="mb-3">mdi-filmstrip</v-icon>
                        <div class="text-h3 font-weight-bold mb-2">{{ formatStats.length }}</div>
                        <div class="text-subtitle-1 text-medium-emphasis">Format Types</div>
                        <div class="text-caption text-medium-emphasis mt-1">
                          {{ formatStats[0]?.name || 'N/A' }} is most common
                        </div>
                      </v-card-text>
                    </v-card>
                  </v-col>
                </v-row>

                <v-row>
                  <!-- Genre Distribution -->
                  <v-col cols="12" lg="6">
                    <v-card class="analytics-card">
                      <v-card-title class="d-flex align-center analytics-card-title">
                        <v-icon start color="primary">mdi-chart-pie</v-icon>
                        Genre Distribution
                      </v-card-title>
                      <v-card-text>
                        <div v-if="visibleGenreStats.length > 0">
                          <div
                            v-for="(genre, index) in visibleGenreStats.slice(0, 10)"
                            :key="genre.name"
                            class="genre-bar-item mb-3"
                          >
                            <div class="d-flex align-center justify-space-between mb-1">
                              <span class="text-subtitle-2">{{ genre.name }}</span>
                              <span class="text-caption text-medium-emphasis">
                                {{ genre.count }} ({{ getGenrePercentage(genre.count) }}%)
                              </span>
                            </div>
                            <v-progress-linear
                              :model-value="getGenrePercentage(genre.count)"
                              :color="getAnalyticsGenreColor(index as number)"
                              height="10"
                              rounded
                              class="analytics-progress-bar"
                            />
                          </div>
                        </div>
                        <div v-else class="text-center text-medium-emphasis py-4">No genre data available</div>
                      </v-card-text>
                    </v-card>
                  </v-col>

                  <!-- Top Tags -->
                  <v-col cols="12" lg="6">
                    <v-card class="analytics-card">
                      <v-card-title class="d-flex align-center analytics-card-title">
                        <v-icon start color="secondary">mdi-label-multiple</v-icon>
                        Top Tags
                      </v-card-title>
                      <v-card-text>
                        <div v-if="studio.tagStats && studio.tagStats.length > 0">
                          <div
                            v-for="(tag, index) in studio.tagStats.slice(0, 10)"
                            :key="tag.name"
                            class="tag-bar-item mb-3"
                          >
                            <div class="d-flex align-center justify-space-between mb-1">
                              <span class="text-subtitle-2">{{ tag.name }}</span>
                              <span class="text-caption text-medium-emphasis"> {{ tag.count }} productions </span>
                            </div>
                            <v-progress-linear
                              :model-value="getTagPercentage(tag.count)"
                              :color="getAnalyticsTagColor(index as number)"
                              height="10"
                              rounded
                              class="analytics-progress-bar"
                            />
                          </div>
                        </div>
                        <div v-else class="text-center text-medium-emphasis py-4">No tag data available</div>
                      </v-card-text>
                    </v-card>
                  </v-col>

                  <!-- Format Distribution -->
                  <v-col cols="12" lg="6">
                    <v-card class="analytics-card">
                      <v-card-title class="d-flex align-center analytics-card-title">
                        <v-icon start color="info">mdi-filmstrip</v-icon>
                        Format Distribution
                      </v-card-title>
                      <v-card-text>
                        <div v-if="formatStats.length > 0">
                          <div v-for="(format, index) in formatStats" :key="format.name" class="format-bar-item mb-3">
                            <div class="d-flex align-center justify-space-between mb-1">
                              <span class="text-subtitle-2">{{ format.name }}</span>
                              <span class="text-caption text-medium-emphasis">
                                {{ format.count }} ({{ getFormatPercentage(format.count) }}%)
                              </span>
                            </div>
                            <v-progress-linear
                              :model-value="getFormatPercentage(format.count)"
                              :color="getAnalyticsFormatColor(index)"
                              height="10"
                              rounded
                              class="analytics-progress-bar"
                            />
                          </div>
                        </div>
                        <div v-else class="text-center text-medium-emphasis py-4">No format data available</div>
                      </v-card-text>
                    </v-card>
                  </v-col>

                  <!-- Average Score Trends -->
                  <v-col cols="12" lg="6">
                    <v-card class="analytics-card">
                      <v-card-title class="d-flex align-center analytics-card-title">
                        <v-icon start color="warning">mdi-chart-line</v-icon>
                        Average Score Trends
                      </v-card-title>
                      <v-card-text>
                        <div v-if="scoreTrendsByYear.length > 0" class="score-trends-chart-container">
                          <svg class="score-trends-svg" viewBox="0 0 600 340" preserveAspectRatio="xMidYMid meet">
                            <!-- Grid lines -->
                            <line
                              v-for="i in 5"
                              :key="`grid-${i}`"
                              :x1="60"
                              :y1="30 + (i - 1) * 60"
                              :x2="580"
                              :y2="30 + (i - 1) * 60"
                              stroke="var(--color-primary-faint)"
                              stroke-width="1"
                            />

                            <!-- Y-axis labels (scores) -->
                            <text
                              v-for="i in 5"
                              :key="`ylabel-${i}`"
                              :x="50"
                              :y="35 + (i - 1) * 60"
                              class="chart-label"
                              text-anchor="end"
                            >
                              {{ 100 - (i - 1) * 20 }}
                            </text>

                            <!-- Line path -->
                            <path
                              :d="scoreLinePath"
                              fill="none"
                              stroke="url(#scoreGradient)"
                              stroke-width="3"
                              stroke-linecap="round"
                              stroke-linejoin="round"
                              class="score-line"
                            />

                            <!-- Area under the line -->
                            <path :d="scoreAreaPath" fill="url(#scoreAreaGradient)" opacity="0.2" />

                            <!-- Data points -->
                            <circle
                              v-for="(point, index) in scoreLinePoints"
                              :key="`point-${index}`"
                              :cx="point.x"
                              :cy="point.y"
                              r="5"
                              :fill="getScoreColor(point.score)"
                              class="score-point"
                            >
                              <title>{{ point.year }}: {{ point.score }}%</title>
                            </circle>

                            <!-- X-axis labels (years) -->
                            <text
                              v-for="(point, index) in scoreLinePoints"
                              v-show="shouldShowYearLabel(index)"
                              :key="`xlabel-${index}`"
                              :x="point.x"
                              y="290"
                              class="chart-label chart-label-year"
                              text-anchor="end"
                              :transform="`rotate(-45, ${point.x}, 290)`"
                            >
                              {{ point.year }}
                            </text>

                            <!-- Gradients -->
                            <defs>
                              <linearGradient id="scoreGradient" x1="0%" y1="0%" x2="100%" y2="0%">
                                <stop offset="0%" style="stop-color: var(--color-primary); stop-opacity: 1" />
                                <stop offset="100%" style="stop-color: var(--color-accent); stop-opacity: 1" />
                              </linearGradient>
                              <linearGradient id="scoreAreaGradient" x1="0%" y1="0%" x2="0%" y2="100%">
                                <stop offset="0%" style="stop-color: var(--color-primary); stop-opacity: 0.4" />
                                <stop offset="100%" style="stop-color: var(--color-primary); stop-opacity: 0" />
                              </linearGradient>
                            </defs>
                          </svg>

                          <!-- Legend -->
                          <div class="chart-legend mt-4">
                            <div class="d-flex align-center justify-center gap-3 flex-wrap">
                              <div class="d-flex align-center">
                                <div class="legend-dot" style="background-color: var(--color-success)"></div>
                                <span class="text-caption">Excellent (75+)</span>
                              </div>
                              <div class="d-flex align-center">
                                <div class="legend-dot" style="background-color: var(--color-score)"></div>
                                <span class="text-caption">Good (50-74)</span>
                              </div>
                              <div class="d-flex align-center">
                                <div class="legend-dot" style="background-color: var(--color-error)"></div>
                                <span class="text-caption">Below Average (&lt;50)</span>
                              </div>
                            </div>
                          </div>
                        </div>
                        <div v-else class="text-center text-medium-emphasis py-4">No score trend data available</div>
                      </v-card-text>
                    </v-card>
                  </v-col>
                </v-row>
              </v-expansion-panel-text>
            </v-expansion-panel>
          </v-expansion-panels>
        </div>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount, watchEffect } from 'vue';
import { useRoute } from 'vue-router';
import { useDisplay } from 'vuetify';
import { api, type ApiResponse } from '@/utils/api';
import { FORMAT_LABELS, getScoreColor } from '@/utils/formatters';
import { filterAdultContent, filterAdultGenres } from '@/utils/contentFilters';
import { sortByYearAndScore } from '@/utils/sorting';
import { paginateWithYearMarkers, type SlotItem } from '@/utils/yearMarkers';
import { useSettings } from '@/composables/useSettings';
import { useCardSize } from '@/composables/useCardSize';
import { useSortable } from '@/composables/useSortable';
import { useAuth } from '@/composables/useAuth';
import { usePersonalization } from '@/composables/usePersonalization';
import { useRerank } from '@/composables/useRerank';
import type { AnimeSummary, RankedTag } from '@/types/entities';

interface StudioProduction {
  anime?: AnimeSummary & { format?: string | null };
  isYearMarker?: false;
  isSpacer?: false;
}

interface StudioPageData {
  name?: string;
  totalProductions?: number;
  mainProductionsCount?: number;
  supportingProductionsCount?: number;
  mainProductions?: StudioProduction[];
  supportingProductions?: StudioProduction[];
  genreStats?: Array<{ name: string; count: number }>;
  tagStats?: Array<{ name: string; count: number }>;
}

type StudioPageResponse = ApiResponse<StudioPageData>;

const route = useRoute();
const { smAndUp } = useDisplay();
const paginationVisible = computed(() => (smAndUp.value ? 7 : 4));
const { includeAdult } = useSettings();
const studioId = computed(() => route.params.id as string);

// ── Data Fetching (two-phase) ──
const studioResponse = ref<StudioPageResponse | null>(null);
const pending = ref(false);
const fetchError = ref<string | null>(null);
const fullDataLoaded = ref(false);

let fetchGeneration = 0;

async function fetchStudio() {
  if (!studioId.value) return;
  const thisGeneration = ++fetchGeneration;
  const id = encodeURIComponent(studioId.value);

  pending.value = true;
  fullDataLoaded.value = false;
  fetchError.value = null;

  // Phase 1: fast initial load with first 24 productions
  try {
    const resp = await api<StudioPageResponse>(`/studio/${id}`, { params: { limit: '24' } });
    if (thisGeneration !== fetchGeneration) return;
    studioResponse.value = resp;
  } catch (e: unknown) {
    if (thisGeneration !== fetchGeneration) return;
    fetchError.value = e instanceof Error ? e.message : 'Failed to load studio details';
    pending.value = false;
    return;
  }
  pending.value = false;

  // Phase 2: load full productions in background for filtering/sorting
  try {
    const full = await api<StudioPageResponse>(`/studio/${id}`);
    if (thisGeneration !== fetchGeneration) return;
    studioResponse.value = full;
  } catch {
    // Transient failure — filters will use partial data.
  }
  if (thisGeneration === fetchGeneration) {
    fullDataLoaded.value = true;
  }
}

onMounted(fetchStudio);
watch(studioId, fetchStudio);

const studio = computed(() => (studioResponse.value?.success ? studioResponse.value.data : null));
const loading = computed(() => pending.value);
const error = computed(() => {
  if (fetchError.value) return fetchError.value || 'Failed to load studio details';
  if (studioResponse.value && !studioResponse.value.success) return 'Failed to load studio details';
  return '';
});

// ── About section state ──
const showAllWikiLinks = ref(false);

// ── Productions sub-tab ──
const productionsSubTab = ref('all');

// ── Filter state ──
const selectedGenres = ref<string[]>([]);
const selectedTags = ref<string[]>([]);
const selectedRatingsRange = ref<[number, number]>([0, 100]);
const selectedFormat = ref('');
const showFilters = ref(false);

// ── Card size ──
const { cardSize, cardColSize, cardsPerRow, showYearMarkers } = useCardSize();

// ── Sort state ──
const { sortBy, sortOrder, sortOptions, toggleSortOrder } = useSortable<'year' | 'score' | 'for-you'>('year', 'desc');

// ── Interest-based "For You" sort (logged-in users only) ──
const { isAuthenticated, whenAuthResolved } = useAuth();
const { fetchEligibility } = usePersonalization();
const { fetchRerankOrder } = useRerank();
const rerankOrder = ref<Map<number, number> | null>(null);

// Default to "For You" for eligible logged-in users (overridable via the sort control).
onMounted(async () => {
  try {
    await whenAuthResolved(); // wait for the boot auth check, no refetch
    // Session-cached: repeat mounts resolve without a network round trip.
    if (isAuthenticated.value && (await fetchEligibility())) {
      sortBy.value = 'for-you';
    }
  } catch {
    // keep default sort
  }
});

const displaySortOptions = computed(() =>
  isAuthenticated.value ? [...sortOptions, { value: 'for-you', title: 'For You' }] : sortOptions,
);

// Fetch a personalized ordering for every loaded production. If the user isn't
// eligible, revert to the default sort so the control isn't stuck on an inert option.
const loadRerankOrder = async () => {
  const ids = [...baseFilteredMainProductions.value, ...baseFilteredSupportingProductions.value]
    .map(p => Number(p.anime?.anilistId))
    .filter(id => Number.isFinite(id) && id > 0);
  rerankOrder.value = await fetchRerankOrder([...new Set(ids)]);
  if (!rerankOrder.value && sortBy.value === 'for-you') {
    sortBy.value = 'year';
  }
};

watch(sortBy, val => {
  if (val === 'for-you' && !rerankOrder.value) loadRerankOrder();
});
// Re-fetch once the full production set has loaded so the ranking covers everything.
watch(
  () => fullDataLoaded.value,
  loaded => {
    if (loaded && sortBy.value === 'for-you') loadRerankOrder();
  },
);

// Sort productions by the active sort, branching to the personalized order for "For You".
const sortProductions = (items: StudioProduction[]): StudioProduction[] => {
  if (sortBy.value === 'for-you' && rerankOrder.value) {
    const order = rerankOrder.value;
    return [...items].sort((a, b) => {
      const ra = order.get(Number(a.anime?.anilistId)) ?? Number.MAX_SAFE_INTEGER;
      const rb = order.get(Number(b.anime?.anilistId)) ?? Number.MAX_SAFE_INTEGER;
      return ra - rb;
    });
  }
  return sortByYearAndScore(items, sortBy.value as 'year' | 'score', sortOrder.value);
};

// ── Include unrated anime in filter ──
const includeUnratedAnime = ref(true);

// ── Display value for rating range slider ──
const displayRatingsRange = ref<[number, number]>([0, 100]);

const onRatingsRangeEnd = () => {
  selectedRatingsRange.value = [...displayRatingsRange.value] as [number, number];
};

// ── Expansion panel states (0 = open, undefined = closed) ──
const analyticsOpen = ref<number | undefined>(0);

// ── Sticky Jump Nav ──
const showStickyNav = ref(false);
const heroRef = ref<HTMLElement | null>(null);

const onScroll = () => {
  if (heroRef.value) {
    const rect = heroRef.value.getBoundingClientRect();
    showStickyNav.value = rect.bottom < 0;
  }
};

onMounted(() => {
  window.addEventListener('scroll', onScroll, { passive: true });
});
onBeforeUnmount(() => {
  window.removeEventListener('scroll', onScroll);
});

const scrollToSection = (id: string) => {
  const el = document.getElementById(id);
  if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
};

// ── Rating filter flag (reused in hasActiveFilters, getFilteredProductions, filterCounts) ──
const hasRatingFilter = computed(
  () => selectedRatingsRange.value[0] > 0 || selectedRatingsRange.value[1] < 100 || !includeUnratedAnime.value,
);

// ── Check if any filters are active ──
const hasActiveFilters = computed(() => {
  return (
    selectedGenres.value.length > 0 ||
    selectedTags.value.length > 0 ||
    selectedFormat.value !== '' ||
    hasRatingFilter.value
  );
});

const visibleGenreStats = computed(() =>
  (studio.value?.genreStats || []).filter(genre => filterAdultGenres([genre.name], includeAdult.value).length > 0),
);

// ── Get filtered productions based on selected genres/tags/ratings/format ──
const getFilteredProductions = (productions: StudioProduction[]) => {
  if (!hasActiveFilters.value) {
    return productions;
  }

  return productions.filter(production => {
    const animeGenres = filterAdultGenres(production.anime?.genres, includeAdult.value);
    const animeTags = production.anime?.tags?.map((t: RankedTag) => t.name) || [];
    const animeScore = production.anime?.averageScore;
    const animeFormat = production.anime?.format;

    const genreMatch = selectedGenres.value.length === 0 || selectedGenres.value.every(g => animeGenres.includes(g));

    const tagMatch = selectedTags.value.length === 0 || selectedTags.value.every(t => animeTags.includes(t));

    const ratingMatch =
      !hasRatingFilter.value ||
      (includeUnratedAnime.value && !animeScore) ||
      (animeScore && animeScore >= selectedRatingsRange.value[0] && animeScore <= selectedRatingsRange.value[1]);

    const formatMatch = !selectedFormat.value || animeFormat === selectedFormat.value;

    return genreMatch && tagMatch && ratingMatch && formatMatch;
  });
};

// ── Base filtered productions (adult content filter only) ──
const baseFilteredMainProductions = computed<StudioProduction[]>(() => {
  if (!studio.value) return [];
  return filterAdultContent(studio.value.mainProductions || [], includeAdult.value);
});

const baseFilteredSupportingProductions = computed<StudioProduction[]>(() => {
  if (!studio.value) return [];
  return filterAdultContent(studio.value.supportingProductions || [], includeAdult.value);
});

// ── Sorted productions ──
const allProductions = computed<StudioProduction[]>(() => {
  const main = baseFilteredMainProductions.value;
  const supporting = baseFilteredSupportingProductions.value;
  return sortProductions([...main, ...supporting]);
});

const sortedMainProductions = computed<StudioProduction[]>(() => {
  return sortProductions([...baseFilteredMainProductions.value]);
});

const sortedSupportingProductions = computed<StudioProduction[]>(() => {
  return sortProductions([...baseFilteredSupportingProductions.value]);
});

// ── Filtered production arrays ──
const filteredAllProductions = computed<StudioProduction[]>(() => getFilteredProductions(allProductions.value));
const filteredMainProductions = computed<StudioProduction[]>(() => getFilteredProductions(sortedMainProductions.value));
const filteredSupportingProductions = computed<StudioProduction[]>(() =>
  getFilteredProductions(sortedSupportingProductions.value),
);

// ── Counts ──
const totalProductionsCount = computed(() => {
  if (!fullDataLoaded.value && studio.value?.totalProductions) return studio.value.totalProductions;
  return allProductions.value.length;
});
const filteredProductionsCount = computed(() => filteredAllProductions.value.length);
const totalMainCount = computed(() => {
  if (!fullDataLoaded.value && studio.value?.mainProductionsCount) return studio.value.mainProductionsCount;
  return sortedMainProductions.value.length;
});
const filteredMainCount = computed(() => filteredMainProductions.value.length);
const totalSupportingCount = computed(() => {
  if (!fullDataLoaded.value && studio.value?.supportingProductionsCount) return studio.value.supportingProductionsCount;
  return sortedSupportingProductions.value.length;
});
const filteredSupportingCount = computed(() => filteredSupportingProductions.value.length);

// ── Active productions for current sub-tab ──
const activeFilteredProductions = computed<StudioProduction[]>(() => {
  if (productionsSubTab.value === 'main') return filteredMainProductions.value;
  if (productionsSubTab.value === 'supporting') return filteredSupportingProductions.value;
  return filteredAllProductions.value;
});

// ── Active total and filtered counts (for current group) ──
const activeTotalCount = computed(() => {
  if (productionsSubTab.value === 'main') return totalMainCount.value;
  if (productionsSubTab.value === 'supporting') return totalSupportingCount.value;
  return totalProductionsCount.value;
});

const activeFilteredCount = computed(() => {
  if (productionsSubTab.value === 'main') return filteredMainCount.value;
  if (productionsSubTab.value === 'supporting') return filteredSupportingCount.value;
  return filteredProductionsCount.value;
});

// ── Available formats ──
const availableFormats = computed(() => {
  const base =
    productionsSubTab.value === 'main'
      ? sortedMainProductions.value
      : productionsSubTab.value === 'supporting'
        ? sortedSupportingProductions.value
        : allProductions.value;
  if (!base.length) return [];
  const counts: Record<string, number> = {};
  base.forEach(p => {
    const fmt = p.anime?.format;
    if (fmt) counts[fmt] = (counts[fmt] || 0) + 1;
  });
  return Object.entries(counts)
    .sort((a, b) => b[1] - a[1])
    .map(([value, count]) => ({ value, title: FORMAT_LABELS[value] || value, count }));
});

// ── Pagination ──
const SLOTS_PER_PAGE = 24;
const currentPage = ref(1);

const paginatedPages = computed<Array<Array<SlotItem<StudioProduction>>> | null>(() => {
  if (sortBy.value !== 'year' || !showYearMarkers.value) {
    return null;
  }
  return paginateWithYearMarkers(activeFilteredProductions.value, cardsPerRow.value, SLOTS_PER_PAGE);
});

const totalPages = computed(() => {
  if (paginatedPages.value) {
    return Math.max(1, paginatedPages.value.length);
  }
  return Math.max(1, Math.ceil(activeFilteredProductions.value.length / SLOTS_PER_PAGE));
});

const activeProductions = computed<Array<SlotItem<StudioProduction>>>(() => {
  if (paginatedPages.value) {
    return paginatedPages.value[currentPage.value - 1] || [];
  }
  const start = (currentPage.value - 1) * SLOTS_PER_PAGE;
  return activeFilteredProductions.value.slice(start, start + SLOTS_PER_PAGE);
});

// ── Scroll to works section on page change (skip initial) ──
let pageInitialized = false;
watch(currentPage, () => {
  if (!pageInitialized) {
    pageInitialized = true;
    return;
  }
  const el = document.getElementById('works');
  if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
});

// ── Reset page when filters, subtab, or sort changes ──
watch(
  [
    productionsSubTab,
    selectedGenres,
    selectedTags,
    selectedRatingsRange,
    includeUnratedAnime,
    selectedFormat,
    sortBy,
    sortOrder,
  ],
  () => {
    currentPage.value = 1;
  },
  { deep: true },
);

// ── Filter counts (computed only for the active tab) ──
const filterCounts = computed<{ genres: Record<string, number>; tags: Record<string, number> }>(() => {
  const empty = { genres: {} as Record<string, number>, tags: {} as Record<string, number> };
  if (!studio.value) return empty;

  const checkGenres = visibleGenreStats.value.map(g => g.name);
  const checkTags = studio.value.tagStats?.map(t => t.name) || [];
  if (checkGenres.length === 0 && checkTags.length === 0) return empty;

  // Pick the productions array for the active tab only
  const productions =
    productionsSubTab.value === 'main'
      ? sortedMainProductions.value
      : productionsSubTab.value === 'supporting'
        ? sortedSupportingProductions.value
        : allProductions.value;

  const filteredCount =
    productionsSubTab.value === 'main'
      ? filteredMainProductions.value.length
      : productionsSubTab.value === 'supporting'
        ? filteredSupportingProductions.value.length
        : filteredAllProductions.value.length;

  const ratingMin = selectedRatingsRange.value[0];
  const ratingMax = selectedRatingsRange.value[1];
  const includeUnrated = includeUnratedAnime.value;
  const curSelectedGenres = selectedGenres.value;
  const curSelectedTags = selectedTags.value;

  const prepared = productions.map(production => {
    const genreSet = new Set<string>(filterAdultGenres(production.anime?.genres, includeAdult.value));
    const tagSet = new Set<string>(production.anime?.tags?.map((t: RankedTag) => t.name) || []);
    const score = production.anime?.averageScore;
    const ratingMatch =
      !hasRatingFilter.value || (includeUnrated && !score) || (score && score >= ratingMin && score <= ratingMax);
    return { genreSet, tagSet, ratingMatch };
  });

  const counts = { genres: {} as Record<string, number>, tags: {} as Record<string, number> };

  const passesTagFilter =
    curSelectedTags.length === 0 ? null : prepared.map(p => curSelectedTags.every(t => p.tagSet.has(t)));

  const passesGenreFilter =
    curSelectedGenres.length === 0 ? null : prepared.map(p => curSelectedGenres.every(g => p.genreSet.has(g)));

  checkGenres.forEach((genre: string) => {
    if (curSelectedGenres.includes(genre)) {
      counts.genres[genre] = filteredCount;
      return;
    }
    let count = 0;
    for (let i = 0; i < prepared.length; i++) {
      const p = prepared[i];
      if (
        p.ratingMatch &&
        (passesTagFilter === null || passesTagFilter[i]) &&
        (passesGenreFilter === null || passesGenreFilter[i]) &&
        p.genreSet.has(genre)
      ) {
        count++;
      }
    }
    counts.genres[genre] = count;
  });

  checkTags.forEach((tag: string) => {
    if (curSelectedTags.includes(tag)) {
      counts.tags[tag] = filteredCount;
      return;
    }
    let count = 0;
    for (let i = 0; i < prepared.length; i++) {
      const p = prepared[i];
      if (
        p.ratingMatch &&
        (passesGenreFilter === null || passesGenreFilter[i]) &&
        (passesTagFilter === null || passesTagFilter[i]) &&
        p.tagSet.has(tag)
      ) {
        count++;
      }
    }
    counts.tags[tag] = count;
  });

  return counts;
});

// ── Toggle filters ──
const toggleGenreFilter = (genre: string) => {
  const index = selectedGenres.value.indexOf(genre);
  if (index === -1) {
    selectedGenres.value = [...selectedGenres.value, genre];
  } else {
    selectedGenres.value = selectedGenres.value.filter(g => g !== genre);
  }
};

const toggleTagFilter = (tag: string) => {
  const index = selectedTags.value.indexOf(tag);
  if (index === -1) {
    selectedTags.value = [...selectedTags.value, tag];
  } else {
    selectedTags.value = selectedTags.value.filter(t => t !== tag);
  }
};

const clearAllFilters = () => {
  selectedGenres.value = [];
  selectedTags.value = [];
  selectedFormat.value = '';
  displayRatingsRange.value = [0, 100];
  selectedRatingsRange.value = [0, 100];
  includeUnratedAnime.value = true;
};

// ── Reset filters when studio changes ──
watch(studioId, () => {
  selectedGenres.value = [];
  selectedTags.value = [];
  selectedFormat.value = '';
  displayRatingsRange.value = [0, 100];
  selectedRatingsRange.value = [0, 100];
  includeUnratedAnime.value = true;
  productionsSubTab.value = 'all';
  showStickyNav.value = false;
});

// ── Analytics computed properties ──
const analyticsGenreColors = ['primary', 'secondary', 'accent', 'success', 'warning', 'error', 'info'];
const getAnalyticsGenreColor = (index: number) => {
  return analyticsGenreColors[index % analyticsGenreColors.length];
};

const analyticsTagColors = ['secondary', 'accent', 'primary', 'info', 'success', 'warning'];
const getAnalyticsTagColor = (index: number) => {
  return analyticsTagColors[index % analyticsTagColors.length];
};

const getGenrePercentage = (count: string | number) => {
  if (totalProductionsCount.value === 0) return 0;
  return Math.round((Number(count) / totalProductionsCount.value) * 100);
};

const getTagPercentage = (count: string | number) => {
  if (totalProductionsCount.value === 0) return 0;
  return Math.round((Number(count) / totalProductionsCount.value) * 100);
};

const formatStats = computed(() => {
  if (!studio.value) return [];

  const formatCounts = new Map<string, number>();

  allProductions.value.forEach(production => {
    const format = production.anime?.format || 'Unknown';
    formatCounts.set(format, (formatCounts.get(format) || 0) + 1);
  });

  return Array.from(formatCounts.entries())
    .map(([name, count]) => ({ name, count }))
    .sort((a, b) => b.count - a.count);
});

const getFormatPercentage = (count: number) => {
  if (totalProductionsCount.value === 0) return 0;
  return Math.round((count / totalProductionsCount.value) * 100);
};

const analyticsFormatColors = ['info', 'success', 'warning', 'error', 'primary', 'secondary'];
const getAnalyticsFormatColor = (index: number) => {
  return analyticsFormatColors[index % analyticsFormatColors.length];
};

const overallAverageScore = computed(() => {
  if (!studio.value || allProductions.value.length === 0) return 0;

  let totalScore = 0;
  let scoreCount = 0;

  allProductions.value.forEach(production => {
    if (production.anime?.averageScore) {
      totalScore += production.anime.averageScore;
      scoreCount++;
    }
  });

  return scoreCount > 0 ? totalScore / scoreCount : 0;
});

const scoreTrendsByYear = computed(() => {
  if (!studio.value) return [];

  const yearScores = new Map<number, { total: number; count: number }>();

  allProductions.value.forEach(production => {
    const year = production.anime?.seasonYear;
    const score = production.anime?.averageScore;

    if (year && score) {
      if (!yearScores.has(year)) {
        yearScores.set(year, { total: 0, count: 0 });
      }
      const yearData = yearScores.get(year)!;
      yearData.total += score;
      yearData.count += 1;
    }
  });

  return Array.from(yearScores.entries())
    .map(([year, data]) => ({
      year,
      averageScore: Math.round(data.total / data.count),
    }))
    .sort((a, b) => a.year - b.year);
});

const scoreLinePoints = computed(() => {
  if (scoreTrendsByYear.value.length === 0) return [];

  const chartWidth = 520;
  const chartHeight = 240;
  const padding = 60;
  const bottomPadding = 30;

  const points = scoreTrendsByYear.value.map((data, index) => {
    const x = padding + (index / (scoreTrendsByYear.value.length - 1 || 1)) * chartWidth;
    const y = bottomPadding + chartHeight - (data.averageScore / 100) * chartHeight;

    return {
      x,
      y,
      year: data.year,
      score: data.averageScore,
    };
  });

  return points;
});

const scoreLinePath = computed(() => {
  if (scoreLinePoints.value.length === 0) return '';

  const points = scoreLinePoints.value;
  if (points.length === 1) {
    return `M ${points[0].x},${points[0].y}`;
  }

  let path = `M ${points[0].x},${points[0].y}`;

  for (let i = 0; i < points.length - 1; i++) {
    const current = points[i];
    const next = points[i + 1];

    const midX = (current.x + next.x) / 2;

    path += ` Q ${current.x},${current.y} ${midX},${(current.y + next.y) / 2}`;
    path += ` Q ${next.x},${next.y} ${next.x},${next.y}`;
  }

  return path;
});

const scoreAreaPath = computed(() => {
  if (scoreLinePoints.value.length === 0) return '';

  const points = scoreLinePoints.value;
  const bottomY = 270;

  let path = `M ${points[0].x},${bottomY}`;
  path += ` L ${points[0].x},${points[0].y}`;

  for (let i = 0; i < points.length - 1; i++) {
    const current = points[i];
    const next = points[i + 1];
    const midX = (current.x + next.x) / 2;

    path += ` Q ${current.x},${current.y} ${midX},${(current.y + next.y) / 2}`;
    path += ` Q ${next.x},${next.y} ${next.x},${next.y}`;
  }

  path += ` L ${points[points.length - 1].x},${bottomY}`;
  path += ' Z';

  return path;
});

const shouldShowYearLabel = (index: number) => {
  const totalYears = scoreTrendsByYear.value.length;

  if (totalYears <= 8) return true;
  if (totalYears <= 16) return index % 2 === 0;
  if (totalYears <= 24) return index % 3 === 0;
  return index % 4 === 0;
};

// ── Set page title ──
watchEffect(() => {
  const title = studio.value ? studio.value.name || 'Unknown Studio' : 'Loading...';
  document.title = title + ' - Anigraph';
});
</script>

<style scoped>
.studio-detail-container {
  max-width: 1280px;
  margin: 0 auto;
  padding-top: 16px;
}

#hero {
  max-width: 1100px;
  margin-left: auto;
  margin-right: auto;
}

/* Scroll sections */
.scroll-sections {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

/* 64px AppBar + 48px sticky jump nav + 16px breathing room */
.scroll-section,
[id='hero'],
[id='works'],
[id='analytics'] {
  scroll-margin-top: 128px;
}

/* Sticky Jump Nav */
.sticky-jump-nav {
  position: fixed;
  top: 64px;
  left: 0;
  right: 0;
  z-index: 100;
  background: rgba(var(--v-theme-surface), 0.92);
  backdrop-filter: blur(12px);
  border-bottom: 1px solid rgba(var(--v-border-color), var(--v-border-opacity, 0.12));
  padding: 8px 16px;
}

.jump-nav-inner {
  max-width: 1280px;
  margin: 0 auto;
  display: flex;
  align-items: center;
  gap: 4px;
  overflow-x: auto;
  scrollbar-width: none;
}

.jump-nav-inner::-webkit-scrollbar {
  display: none;
}

.jump-link {
  color: var(--color-text-muted);
  text-decoration: none;
  font-size: 0.875rem;
  font-weight: 500;
  padding: 6px 12px;
  border-radius: var(--radius-pill);
  white-space: nowrap;
  transition: all 0.2s ease;
}

.jump-link:hover {
  color: rgb(var(--v-theme-primary));
  background: var(--color-primary-faint);
}

.nav-slide-enter-active,
.nav-slide-leave-active {
  transition:
    transform 0.3s ease,
    opacity 0.3s ease;
}

.nav-slide-enter-from,
.nav-slide-leave-to {
  transform: translateY(-100%);
  opacity: 0;
}

/* Timeline select */
.timeline-select :deep(.v-field) {
  background-color: rgba(var(--color-bg-rgb), 0.8);
  border-color: var(--color-primary-strong);
}

/* Filter Chips */
.cursor-pointer {
  cursor: pointer;
}

.selected-genre-filter {
  background: var(--gradient-primary) !important;
  color: var(--color-text) !important;
  border-color: transparent !important;
  font-weight: 600;
  box-shadow: 0 0 12px rgba(var(--color-primary-rgb), 0.4);
  margin: 3px !important;
}

.selected-genre-filter:hover {
  transform: translateY(-2px) !important;
  box-shadow: 0 4px 16px var(--color-primary-border-focus) !important;
}

.selected-genre-filter :deep(.v-icon) {
  color: var(--color-text) !important;
}

.selected-tag-filter {
  background: var(--gradient-secondary) !important;
  color: var(--color-text) !important;
  font-weight: 600;
  box-shadow: 0 0 12px rgba(var(--color-secondary-rgb), 0.4);
  margin: 3px !important;
}

.selected-tag-filter:hover {
  transform: translateY(-2px) !important;
  box-shadow: 0 4px 16px rgba(var(--color-secondary-rgb), 0.5) !important;
}

.selected-tag-filter :deep(.v-icon) {
  color: var(--color-text) !important;
}

/* Analytics */
.analytics-card {
  background: linear-gradient(135deg, rgba(var(--color-surface-rgb), 0.7) 0%, rgba(var(--color-bg-rgb), 0.9) 100%);
  backdrop-filter: blur(10px);
  border: 1px solid var(--color-primary-medium);
  transition: all var(--transition-base);
  height: 100%;
}

.analytics-card:hover {
  border-color: rgba(var(--color-primary-rgb), 0.4);
  box-shadow: var(--shadow-glow);
  transform: translateY(-2px);
}

.analytics-card-title {
  font-weight: 600;
  font-size: 1.1rem;
  padding: 20px 24px 16px;
}

.analytics-progress-bar {
  box-shadow: 0 2px 8px var(--color-primary-medium);
}

.genre-bar-item,
.tag-bar-item {
  transition: all 0.3s ease;
  padding: 8px;
  border-radius: 8px;
}

.genre-bar-item:hover,
.tag-bar-item:hover {
  transform: translateX(8px);
  background-color: var(--color-primary-faint);
}

.format-bar-item {
  transition: all 0.3s ease;
  padding: 8px;
  border-radius: 8px;
}

.format-bar-item:hover {
  transform: translateX(8px);
  background-color: var(--color-primary-faint);
}

/* Statistics Cards */
.stat-card {
  background: linear-gradient(135deg, rgba(var(--color-surface-rgb), 0.7) 0%, rgba(var(--color-bg-rgb), 0.9) 100%);
  backdrop-filter: blur(10px);
  border: 1px solid var(--color-primary-medium);
  transition: all 0.3s ease;
  height: 100%;
}

.stat-card:hover {
  border-color: rgba(var(--color-primary-rgb), 0.4);
  box-shadow: 0 8px 24px var(--color-primary-medium);
  transform: translateY(-4px);
}

/* Score Trends Line Graph */
.score-trends-chart-container {
  position: relative;
  width: 100%;
  padding: 16px 0;
}

.score-trends-svg {
  width: 100%;
  height: auto;
  overflow: visible;
}

.chart-label {
  fill: rgba(var(--color-text-rgb), 0.7);
  font-size: 12px;
  font-family:
    system-ui,
    -apple-system,
    sans-serif;
}

.chart-label-year {
  font-size: 11px;
  font-weight: 500;
}

.score-line {
  filter: drop-shadow(0 2px 4px var(--color-primary-strong));
  transition: all 0.3s ease;
}

.score-point {
  cursor: pointer;
  transition: all 0.3s ease;
  filter: drop-shadow(0 2px 4px rgba(0, 0, 0, 0.3));
}

.score-point:hover {
  r: 7;
  filter: drop-shadow(0 3px 6px rgba(0, 0, 0, 0.4));
}

.chart-legend {
  display: flex;
  justify-content: center;
  gap: 16px;
}

.legend-dot {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  margin-right: 6px;
  box-shadow: 0 2px 4px rgba(0, 0, 0, 0.2);
}

/* Responsive */
@media (max-width: 960px) {
  .analytics-card {
    margin-bottom: 16px;
  }
}

@media (max-width: 600px) {
  .timeline-select {
    max-width: 100% !important;
    width: 100%;
  }
}
</style>
