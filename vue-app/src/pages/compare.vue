<template>
  <v-app>
    <AppBar />

    <v-main>
      <v-container fluid>
        <!-- Page Header -->
        <ViewToolbar>
          <template #left>
            <div class="page-title-section">
              <div class="d-flex align-center">
                <v-icon color="primary" size="28" class="mr-2">mdi-scale-balance</v-icon>
                <h1 class="text-h5 font-weight-bold mb-0">Compare Anime</h1>
              </div>
              <p class="text-caption text-medium-emphasis ml-9 mb-0">
                Compare up to {{ MAX_COMPARE }} anime side by side
              </p>
            </div>
          </template>
          <template v-if="animeList.length > 0" #right>
            <v-btn color="error" variant="tonal" size="small" @click="clearAll">
              <v-icon start>mdi-delete-sweep</v-icon>
              Clear All
            </v-btn>
          </template>
        </ViewToolbar>

        <!-- Add Anime Search -->
        <section class="compare-workbench mt-4 mb-6">
          <div class="compare-workbench__search">
            <v-autocomplete
              :key="searchKey"
              v-model="selectedSearchItem"
              v-model:search="searchQuery"
              :items="searchResults"
              :loading="searchLoading"
              item-title="displayTitle"
              item-value="id"
              label="Add anime to compare..."
              placeholder="Start typing to search..."
              autocomplete="off"
              prepend-inner-icon="mdi-plus-circle-outline"
              variant="outlined"
              density="comfortable"
              rounded
              clearable
              no-filter
              return-object
              hide-details
              :disabled="animeList.length >= MAX_COMPARE"
              @update:search="handleSearch"
              @update:model-value="onSearchSelect"
            >
              <template #item="{ props, item }">
                <v-list-item v-bind="props" :subtitle="item.raw.displaySubtitle" @mousedown.prevent>
                  <template #prepend>
                    <v-avatar v-if="item.raw.coverImage" :image="item.raw.coverImage" rounded="sm" />
                    <v-avatar v-else color="grey" rounded="sm">
                      <v-icon>mdi-filmstrip</v-icon>
                    </v-avatar>
                  </template>
                </v-list-item>
              </template>
              <template #no-data>
                <v-list-item>
                  <v-list-item-title v-if="animeList.length >= MAX_COMPARE">
                    Maximum of {{ MAX_COMPARE }} anime reached
                  </v-list-item-title>
                  <v-list-item-title v-else-if="searchQuery && searchQuery.length >= 2">
                    No results found
                  </v-list-item-title>
                  <v-list-item-title v-else> Start typing to search for anime </v-list-item-title>
                </v-list-item>
              </template>
            </v-autocomplete>
          </div>
        </section>

        <Transition name="compare-jump-nav-fade">
          <div
            v-if="animeList.length > 0 && !loading && pastWorkbench"
            class="compare-jump-nav compare-jump-nav--floating"
          >
            <v-btn
              v-if="animeList.length >= 2"
              variant="text"
              size="small"
              prepend-icon="mdi-link-variant"
              @click="scrollToSection('compare-summary')"
              >Summary</v-btn
            >
            <v-btn
              v-if="animeList.length >= 2 && hasSimilarityData"
              variant="text"
              size="small"
              prepend-icon="mdi-chart-arc"
              @click="scrollToSection('compare-similarity')"
              >Similarity</v-btn
            >
            <v-btn
              variant="text"
              size="small"
              prepend-icon="mdi-format-list-bulleted"
              @click="scrollToSection('compare-details')"
              >Details</v-btn
            >
            <v-btn
              v-if="animeList.length >= 2"
              variant="text"
              size="small"
              prepend-icon="mdi-graph"
              @click="scrollToSection('compare-connections')"
              >Connections</v-btn
            >
          </div>
        </Transition>

        <div ref="workbenchSentinel" class="compare-workbench-sentinel" aria-hidden="true"></div>

        <!-- Empty State -->
        <div v-if="animeList.length === 0 && !loading" class="compare-empty">
          <div class="compare-empty__hero">
            <v-icon size="72" color="grey">mdi-scale-balance</v-icon>
            <h2 class="text-h5 mt-3">No anime selected</h2>
            <p class="text-body-1 text-medium-emphasis mt-1">Search above, or revisit a recent comparison below</p>
          </div>

          <div v-if="recentComparisons.length > 0" class="compare-empty__recent">
            <div class="d-flex align-center justify-space-between mb-2">
              <h3 class="text-subtitle-1 font-weight-medium mb-0">
                <v-icon size="18" class="mr-1">mdi-history</v-icon>
                Recent comparisons
              </h3>
            </div>
            <div class="compare-recent-grid">
              <button
                v-for="entry in recentComparisons"
                :key="entry.timestamp"
                type="button"
                class="compare-recent-card"
                @click="loadRecent(entry)"
              >
                <v-btn
                  icon
                  size="x-small"
                  variant="flat"
                  color="error"
                  class="compare-recent-card__remove"
                  @click.stop="removeRecent(entry)"
                >
                  <v-icon size="14">mdi-close</v-icon>
                </v-btn>
                <div class="compare-recent-card__covers">
                  <div
                    v-for="(cover, idx) in entry.covers.slice(0, 4)"
                    :key="idx"
                    class="compare-recent-card__cover"
                    :style="cover ? { backgroundImage: `url(${cover})` } : undefined"
                  >
                    <v-icon v-if="!cover" size="20" color="grey">mdi-filmstrip</v-icon>
                  </div>
                </div>
                <div class="compare-recent-card__titles">
                  <span v-for="(title, idx) in entry.titles" :key="idx" class="text-caption">
                    {{ title }}<span v-if="idx < entry.titles.length - 1"> · </span>
                  </span>
                </div>
              </button>
            </div>
          </div>
        </div>

        <!-- Loading State -->
        <div v-else-if="loading" class="text-center py-12">
          <v-progress-circular indeterminate color="primary" size="64" />
          <p class="text-h6 mt-4">Loading anime data...</p>
        </div>

        <section v-else-if="animeList.length >= 2" id="compare-summary" class="compare-overview-card compare-section">
          <h2 class="text-h5 mb-0 compare-overview-card__title">Summary</h2>

          <div v-if="relationsLoading || sharedFranchiseGroups.length > 0" class="compare-overview-card__relations">
            <v-progress-circular v-if="relationsLoading" indeterminate size="16" width="2" />
            <template v-else>
              <div
                v-for="group in sharedFranchiseGroups"
                :key="`franchise-${group.id}`"
                class="compare-overview-card__relation"
              >
                <v-icon size="16" color="primary" class="compare-overview-card__relation-icon">mdi-link-variant</v-icon>
                <span class="compare-overview-card__relation-text">
                  <span class="compare-overview-card__relation-label">Franchise</span>
                  <span class="compare-overview-card__relation-name">{{ group.name }}</span>
                  <span class="compare-overview-card__relation-separator">·</span>
                  <template v-for="(m, idx) in group.members" :key="`member-${m.anilistId}`">
                    <span class="compare-overview-card__relation-member">{{ animeDisplayTitle(m) }}</span
                    ><span v-if="idx < group.members.length - 1">, </span>
                  </template>
                </span>
              </div>
            </template>
          </div>

          <div v-if="summaryStats.length > 0" class="compare-stat-row">
            <div v-for="stat in summaryStats" :key="stat.key" class="compare-stat">
              <div class="compare-stat__value">{{ stat.value }}</div>
              <div class="compare-stat__label">{{ stat.label }}</div>
            </div>
          </div>
          <p v-else-if="!relationsLoading" class="compare-overview-card__empty text-body-2 text-medium-emphasis">
            No shared genres, tags, studios, or staff between these entries.
          </p>
        </section>

        <!-- Similarity Analysis (combined: radar profile + pairwise scores) -->
        <section
          v-if="animeList.length >= 2 && hasSimilarityData"
          id="compare-similarity"
          class="compare-similarity-card compare-section mt-6"
        >
          <div class="compare-section-heading">
            <div class="d-flex align-center">
              <v-icon start color="primary">mdi-chart-arc</v-icon>
              <h2 class="text-h6 mb-0">Similarity</h2>
              <v-progress-circular v-if="similarityLoading" indeterminate size="18" width="2" class="ml-3" />
            </div>
          </div>

          <div v-if="hasRadarData" class="compare-similarity-card__chart">
            <div class="compare-legend">
              <button
                v-for="ds in radarDatasets"
                :key="ds.anilistId"
                type="button"
                class="compare-legend__item"
                :class="{
                  'compare-legend__item--selected': selectedRadarIds.has(ds.anilistId),
                  'compare-legend__item--dimmed': ds.dimmed,
                }"
                @click="toggleRadarSelection(ds.anilistId)"
              >
                <span class="radar-legend-dot" :style="{ background: ds.color }"></span>
                <span class="text-caption">{{ ds.label }}</span>
              </button>
              <button
                v-if="selectedRadarIds.size > 0"
                type="button"
                class="compare-legend__clear text-caption"
                @click="selectedRadarIds = new Set()"
              >
                Clear
              </button>
            </div>
            <CompareRadarChart
              :axes="unifiedRadarAxes"
              :datasets="radarDatasets"
              max-width="720px"
              label-size="12px"
              :dot-radius="5"
              :stroke-width="2.5"
            />
          </div>

          <div v-if="matchedPairs.length > 0">
            <div class="compare-section-heading compare-section-heading--subtle">
              <h3 class="text-subtitle-1 mb-0">Opening matches</h3>
            </div>
            <div class="pairwise-grid">
              <div v-for="pair in matchedPairs" :key="`${pair.a.anilistId}-${pair.b.anilistId}`" class="pairwise-card">
                <div class="pairwise-pair">
                  <RouterLink :to="`/anime/${pair.a.anilistId}`" class="pairwise-anime">
                    <v-avatar
                      :image="pair.a.coverImage_extraLarge || pair.a.coverImage_large || pair.a.coverImage || undefined"
                      size="40"
                      rounded="sm"
                    />
                    <span class="pairwise-name text-body-2 font-weight-medium">{{
                      pair.a.titleEnglish || pair.a.title || pair.a.titleRomaji
                    }}</span>
                  </RouterLink>
                  <v-icon size="20" color="primary" class="mx-2">mdi-swap-horizontal</v-icon>
                  <RouterLink :to="`/anime/${pair.b.anilistId}`" class="pairwise-anime">
                    <v-avatar
                      :image="pair.b.coverImage_extraLarge || pair.b.coverImage_large || pair.b.coverImage || undefined"
                      size="40"
                      rounded="sm"
                    />
                    <span class="pairwise-name text-body-2 font-weight-medium">{{
                      pair.b.titleEnglish || pair.b.title || pair.b.titleRomaji
                    }}</span>
                  </RouterLink>
                </div>
                <v-chip
                  :color="pair.similarity! >= 0.7 ? 'success' : pair.similarity! >= 0.5 ? 'primary' : 'warning'"
                  size="default"
                  class="mt-2"
                >
                  {{ Math.round(pair.similarity! * 100) }}% similar
                </v-chip>
                <div v-if="pair.sourceOpNumber && pair.targetOpNumber" class="text-caption text-medium-emphasis mt-1">
                  Best match:
                  <RouterLink
                    :to="{
                      path: `/anime/${pair.a.anilistId}`,
                      query: { op: pair.sourceOpNumber },
                      hash: '#similar-ops',
                    }"
                    class="pairwise-op-link"
                    >{{ pair.a.titleEnglish || pair.a.title || pair.a.titleRomaji }} OP{{
                      pair.sourceOpNumber
                    }}</RouterLink
                  >
                  <span v-if="pair.targetOpNumber">
                    and
                    <RouterLink
                      :to="{
                        path: `/anime/${pair.b.anilistId}`,
                        query: { op: pair.targetOpNumber },
                        hash: '#similar-ops',
                      }"
                      class="pairwise-op-link"
                      >{{ pair.b.titleEnglish || pair.b.title || pair.b.titleRomaji }} OP{{
                        pair.targetOpNumber
                      }}</RouterLink
                    >
                  </span>
                </div>
              </div>
            </div>
          </div>
        </section>

        <!-- Comparison Table -->
        <section
          v-if="animeList.length > 0 && !loading"
          id="compare-details"
          class="compare-details-card compare-section"
        >
          <div class="compare-section-heading">
            <h2 class="text-h6 mb-0">Details</h2>
            <v-btn-toggle
              v-if="animeList.length >= 2"
              v-model="chipFilter"
              mandatory
              density="compact"
              variant="outlined"
              divided
              class="compare-chip-filter"
            >
              <v-btn value="all" size="small">All</v-btn>
              <v-btn value="shared" size="small">
                <v-icon start size="16">mdi-set-center</v-icon>
                Shared
              </v-btn>
              <v-btn value="unique" size="small">
                <v-icon start size="16">mdi-set-left-right</v-icon>
                Unique
              </v-btn>
            </v-btn-toggle>
          </div>
          <div class="compare-grid" :style="gridColumns">
            <!-- Sticky Header: Cover Images + Titles -->
            <div class="compare-label-cell compare-header-label"></div>
            <div v-for="anime in animeList" :key="`header-${anime.anilistId}`" class="compare-cell compare-header-cell">
              <div class="compare-cover-wrapper">
                <v-btn
                  icon
                  size="x-small"
                  variant="flat"
                  color="error"
                  class="compare-remove-btn"
                  @click="removeAnime(anime.anilistId)"
                >
                  <v-icon size="14">mdi-close</v-icon>
                </v-btn>
                <v-btn
                  v-if="isAuthenticated"
                  icon
                  size="x-small"
                  variant="flat"
                  :color="isFavorited(anime.anilistId) ? 'red' : 'grey'"
                  class="compare-fav-btn"
                  @click="handleToggleFavorite(anime.anilistId)"
                >
                  <v-icon size="14">{{ isFavorited(anime.anilistId) ? 'mdi-heart' : 'mdi-heart-outline' }}</v-icon>
                </v-btn>
                <RouterLink :to="`/anime/${anime.anilistId}`">
                  <v-img
                    :src="
                      anime.coverImage_extraLarge ||
                      anime.coverImage_large ||
                      anime.coverImage ||
                      '/placeholder-anime.jpg'
                    "
                    :aspect-ratio="0.7"
                    cover
                    class="compare-cover-img"
                  />
                </RouterLink>
              </div>
              <RouterLink :to="`/anime/${anime.anilistId}`" class="compare-title-link">
                <h3 class="compare-title text-subtitle-1 font-weight-bold mt-2">
                  {{ anime.titleEnglish || anime.title || anime.titleRomaji }}
                </h3>
              </RouterLink>
              <p
                v-if="anime.titleEnglish && anime.title && anime.titleEnglish !== anime.title"
                class="text-caption text-medium-emphasis"
              >
                {{ anime.title }}
              </p>
            </div>

            <!-- Score -->
            <CompareRow label="Score" icon="mdi-star">
              <template v-for="anime in animeList" :key="`score-${anime.anilistId}`">
                <div class="compare-cell">
                  <v-chip v-if="anime.averageScore" variant="tonal" size="default">
                    <v-icon start color="amber">mdi-star</v-icon>
                    {{ anime.averageScore }}
                  </v-chip>
                  <span v-else class="text-medium-emphasis">--</span>
                </div>
              </template>
            </CompareRow>

            <!-- Format -->
            <CompareRow label="Format" icon="mdi-filmstrip">
              <template v-for="anime in animeList" :key="`format-${anime.anilistId}`">
                <div class="compare-cell">
                  {{ anime.format ? formatAnimeFormat(anime.format) : '--' }}
                </div>
              </template>
            </CompareRow>

            <!-- Season / Year -->
            <CompareRow label="Season" icon="mdi-calendar">
              <template v-for="anime in animeList" :key="`season-${anime.anilistId}`">
                <div class="compare-cell">
                  {{ formatSeasonYear(anime.season, anime.seasonYear) || '--' }}
                </div>
              </template>
            </CompareRow>

            <!-- Status -->
            <CompareRow label="Status" icon="mdi-information-outline">
              <template v-for="anime in animeList" :key="`status-${anime.anilistId}`">
                <div class="compare-cell">
                  {{ anime.status || '--' }}
                </div>
              </template>
            </CompareRow>

            <!-- Episodes -->
            <CompareRow label="Episodes" icon="mdi-play-box-multiple">
              <template v-for="anime in animeList" :key="`episodes-${anime.anilistId}`">
                <div class="compare-cell">
                  <template v-if="anime.episodes">
                    {{ anime.episodes }} ep{{ anime.episodes > 1 ? 's' : '' }}
                    <span v-if="anime.duration" class="text-caption text-medium-emphasis">
                      ({{ anime.duration }} min each)
                    </span>
                  </template>
                  <span v-else class="text-medium-emphasis">--</span>
                </div>
              </template>
            </CompareRow>

            <!-- Studios -->
            <CompareRow label="Studios" icon="mdi-domain">
              <template v-for="anime in animeList" :key="`studios-${anime.anilistId}`">
                <div class="compare-cell">
                  <template v-if="namedStudios(anime).length > 0">
                    <div class="d-flex flex-wrap" style="gap: 4px">
                      <v-chip
                        v-for="studio in namedStudios(anime)"
                        :key="studio.name"
                        size="small"
                        variant="tonal"
                        :to="`/studio/${studio.name}`"
                      >
                        {{ studio.name }}
                      </v-chip>
                    </div>
                  </template>
                  <span v-else class="text-medium-emphasis">--</span>
                </div>
              </template>
            </CompareRow>

            <!-- Genres -->
            <CompareRow label="Genres" icon="mdi-tag-multiple">
              <template v-for="anime in animeList" :key="`genres-${anime.anilistId}`">
                <div class="compare-cell">
                  <template v-if="filteredGenres(anime).length > 0">
                    <div class="d-flex flex-wrap" style="gap: 4px">
                      <v-chip
                        v-for="genre in filteredGenres(anime)"
                        :key="genre"
                        size="small"
                        variant="outlined"
                        :color="isSharedGenre(genre) ? 'primary' : undefined"
                      >
                        {{ genre }}
                      </v-chip>
                    </div>
                  </template>
                  <span v-else class="text-medium-emphasis">--</span>
                </div>
              </template>
            </CompareRow>

            <!-- Tags -->
            <CompareRow label="Tags" icon="mdi-label-multiple">
              <template v-for="anime in animeList" :key="`tags-${anime.anilistId}`">
                <div class="compare-cell">
                  <template v-if="filteredTags(anime).length > 0">
                    <div class="d-flex flex-wrap" style="gap: 4px">
                      <v-chip
                        v-for="tag in filteredTags(anime)"
                        :key="tag.name"
                        size="small"
                        variant="tonal"
                        :color="isSharedTag(tag.name) ? 'primary' : undefined"
                      >
                        {{ tag.name }}
                      </v-chip>
                    </div>
                  </template>
                  <span v-else class="text-medium-emphasis">--</span>
                </div>
              </template>
            </CompareRow>
          </div>
        </section>

        <!-- Combined Connection Graph -->
        <v-expansion-panels
          v-if="animeList.length >= 2"
          id="compare-connections"
          v-model="connectionsPanel"
          class="mt-4 compare-section compare-connections-panel"
        >
          <v-expansion-panel value="connections" eager>
            <v-expansion-panel-title>
              <div class="d-flex align-center">
                <v-icon start color="primary">mdi-graph</v-icon>
                <span class="text-h6">Connections &amp; Shared Staff</span>
                <v-progress-circular v-if="graphLoading" indeterminate size="18" width="2" class="ml-3" />
              </div>
            </v-expansion-panel-title>
            <v-expansion-panel-text>
              <CompareGraph :anime-list="animeList" :graph-data-map="graphDataMap" :shared-staff="sharedStaff" />
            </v-expansion-panel-text>
          </v-expansion-panel>
        </v-expansion-panels>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { ref, computed, watch, reactive, onMounted, onBeforeUnmount } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { useDisplay } from 'vuetify';
import {
  getAnimeGraph,
  getAnimeRelations,
  getCompareAnimeById,
  getCompareBatch,
  getCompareSimilarOps,
  searchUnifiedAnime,
} from '~/utils/api';
import type { CompareSimilarOpPair } from '~/utils/api-anime';
import { formatAnimeFormat, formatSeasonYear } from '~/utils/formatters';
import { useSettings } from '~/composables/useSettings';
import { useAuth } from '~/composables/useAuth';
import { useFavorites } from '~/composables/useFavorites';
import { useCompareHistory, type CompareHistoryEntry } from '~/composables/useCompareHistory';
import type { AnimeRelation, FranchiseRef, NamedItem, RankedTag, StaffCredit } from '~/types/entities';
import type { GraphData } from '~/types/graph';
import type { CompareAnimeResponse } from '~/types/api';
import CompareRadarChart from '~/components/CompareRadarChart.vue';
import CompareGraph from '~/components/CompareGraph.vue';
import { filterAdultGenres } from '~/utils/contentFilters';

interface CompareAnime extends CompareAnimeResponse {
  staff?: StaffCredit[];
  franchise?: FranchiseRef | null;
  coverImage_large?: string;
  coverImage_extraLarge?: string;
  opCount?: number | null;
}

interface CompareSearchResult {
  id: number | string;
  displayTitle: string;
  displaySubtitle: string;
  coverImage?: string;
}

const route = useRoute();
const router = useRouter();
const { includeAdult } = useSettings();
const { isAuthenticated } = useAuth();
const { isFavorited, toggleFavorite: toggleFav, fetchFavorites } = useFavorites();
const { getHistory: getCompareHistory, saveComparison, removeComparison } = useCompareHistory();

const recentComparisons = ref<CompareHistoryEntry[]>([]);
const refreshRecentComparisons = () => {
  recentComparisons.value = getCompareHistory();
};
refreshRecentComparisons();

// Fetch favorites on mount if authenticated
if (isAuthenticated.value) fetchFavorites();

const scrollToSection = (id: string) => {
  document.getElementById(id)?.scrollIntoView({ behavior: 'smooth' });
};

const MAX_COMPARE = 4;
// ── Anime data ──
const animeList = ref<CompareAnime[]>([]);
const loading = ref(false);

const { mobile: isCompact } = useDisplay();

const gridColumns = computed(() => {
  const count = Math.max(animeList.value.length, 1);
  if (isCompact.value) {
    return { 'grid-template-columns': `96px repeat(${count}, 72vw)` };
  }
  return { 'grid-template-columns': `140px repeat(${count}, minmax(200px, 280px))` };
});

// ── Search ──
const searchQuery = ref('');
const selectedSearchItem = ref<CompareSearchResult | null>(null);
const searchResults = ref<CompareSearchResult[]>([]);
const searchLoading = ref(false);
let searchTimeout: ReturnType<typeof setTimeout> | null = null;
let searchRequestToken = 0;

const handleSearch = (query: string) => {
  const requestToken = ++searchRequestToken;
  if (!query || query.length < 2) {
    searchResults.value = [];
    searchLoading.value = false;
    return;
  }
  if (searchTimeout) clearTimeout(searchTimeout);
  searchTimeout = setTimeout(async () => {
    searchLoading.value = true;
    try {
      const response = await searchUnifiedAnime(query, 8);
      if (requestToken !== searchRequestToken) {
        return;
      }
      if (response.success && response.results?.anime) {
        const existingIds = new Set(animeList.value.map(a => a.anilistId));
        searchResults.value = response.results.anime
          .filter(a => !existingIds.has(a.id))
          .map(anime => ({
            id: anime.id,
            displayTitle: anime.titleEnglish || anime.titleRomaji || anime.title || '',
            displaySubtitle: [anime.format, anime.seasonYear].filter(Boolean).join(' · '),
            coverImage: anime.coverImage,
          }));
      }
    } catch (e) {
      if (requestToken !== searchRequestToken) {
        return;
      }
      console.error('Compare search error:', e);
      searchResults.value = [];
    } finally {
      if (requestToken === searchRequestToken) {
        searchLoading.value = false;
      }
    }
  }, 300);
};

const searchKey = ref(0);

const onSearchSelect = async (item: CompareSearchResult | null) => {
  if (!item || animeList.value.length >= MAX_COMPARE) return;
  const id = item.id;
  selectedSearchItem.value = null;
  searchQuery.value = '';
  searchResults.value = [];
  searchKey.value++;
  await addAnimeById(id);
};

const addAnimeById = async (id: string | number) => {
  if (animeList.value.some(a => String(a.anilistId) === String(id))) return;
  loading.value = true;
  try {
    const response = await getCompareAnimeById(id);
    if (response.success && response.data) {
      animeList.value.push(response.data);
      syncUrlParams();
    }
  } catch (e) {
    console.error('Error fetching anime:', e);
  } finally {
    loading.value = false;
  }
};

const removeAnime = (anilistId: string | number) => {
  animeList.value = animeList.value.filter(a => a.anilistId !== anilistId);
  syncUrlParams();
};

const clearAll = () => {
  animeList.value = [];
  syncUrlParams();
};

// ── URL sync ──
const syncUrlParams = () => {
  const ids = animeList.value.map(a => a.anilistId).join(',');
  router.replace({
    path: '/compare',
    query: ids ? { ids } : {},
  });
};

// Load from URL on mount. One call fetches anime + graphs + relations.
const loadIds = async (ids: (string | number)[]) => {
  const trimmed = ids.slice(0, MAX_COMPARE);
  if (trimmed.length === 0) return;

  loading.value = true;
  try {
    const response = await getCompareBatch(trimmed);
    if (!response.success || !response.data) return;
    for (const id of trimmed) {
      const key = String(id);
      const detail = response.data.anime[key];
      if (detail) animeList.value.push(detail);
      if (response.data.graphs[key] !== undefined) {
        graphDataMap[key] = response.data.graphs[key];
      }
      if (response.data.relations[key] !== undefined) {
        relationsMap[key] = response.data.relations[key] || [];
      }
    }
  } finally {
    loading.value = false;
  }
};

const loadFromUrl = async () => {
  const idsParam = route.query.ids as string;
  if (!idsParam) return;
  const ids = idsParam.split(',').filter(Boolean);
  await loadIds(ids);
};
loadFromUrl();

// ── Comparison helpers ──
type ChipFilter = 'all' | 'shared' | 'unique';
const chipFilter = ref<ChipFilter>('all');

const genresForAnime = (anime: CompareAnime): string[] => {
  return filterAdultGenres(anime.genres, includeAdult.value);
};

const filteredGenres = (anime: CompareAnime) => {
  const genres = genresForAnime(anime);
  if (chipFilter.value === 'all' || animeList.value.length < 2) return genres;
  return genres.filter(g => (chipFilter.value === 'shared' ? isSharedGenre(g) : !isSharedGenre(g)));
};

const filteredTags = (anime: CompareAnime) => {
  const tags = anime.tags || [];
  if (chipFilter.value === 'all' || animeList.value.length < 2) return tags;
  return tags.filter((t: RankedTag) => (chipFilter.value === 'shared' ? isSharedTag(t.name) : !isSharedTag(t.name)));
};

const namedStudios = (anime: CompareAnime): NamedItem[] => {
  const studios = (anime.studios || []).filter(
    (studio): studio is NamedItem => typeof studio !== 'string' && !!studio.name,
  );
  if (chipFilter.value === 'all' || animeList.value.length < 2) return studios;
  return studios.filter(s => (chipFilter.value === 'shared' ? isSharedStudio(s.name) : !isSharedStudio(s.name)));
};

const allGenreSets = computed(() => animeList.value.map(a => new Set(genresForAnime(a))));
const isSharedGenre = (genre: string) => {
  if (animeList.value.length < 2) return false;
  return allGenreSets.value.filter(s => s.has(genre)).length >= 2;
};

const allTagSets = computed(() => animeList.value.map(a => new Set((a.tags || []).map((t: RankedTag) => t.name))));
const isSharedTag = (tagName: string) => {
  if (animeList.value.length < 2) return false;
  return allTagSets.value.filter(s => s.has(tagName)).length >= 2;
};

const allStudioSets = computed(() =>
  animeList.value.map(
    a => new Set((a.studios || []).filter((s): s is NamedItem => typeof s !== 'string' && !!s.name).map(s => s.name)),
  ),
);
const isSharedStudio = (name: string) => {
  if (animeList.value.length < 2) return false;
  return allStudioSets.value.filter(s => s.has(name)).length >= 2;
};

const sharedCounts = computed(() => {
  if (animeList.value.length < 2) {
    return { genres: 0, tags: 0, studios: 0, staff: 0 };
  }
  const unionSet = (sets: Set<string>[]) => {
    const u = new Set<string>();
    for (const s of sets) for (const v of s) u.add(v);
    return u;
  };
  const countShared = (sets: Set<string>[]) => {
    let n = 0;
    for (const v of unionSet(sets)) {
      if (sets.filter(s => s.has(v)).length >= 2) n++;
    }
    return n;
  };
  return {
    genres: countShared(allGenreSets.value),
    tags: countShared(allTagSets.value),
    studios: countShared(allStudioSets.value),
    staff: sharedStaff.value.length,
  };
});

const summaryStats = computed(() => {
  const c = sharedCounts.value;
  const stats: { key: string; value: number; label: string }[] = [];
  if (c.genres)
    stats.push({ key: 'genres', value: c.genres, label: c.genres === 1 ? 'shared genre' : 'shared genres' });
  if (c.tags) stats.push({ key: 'tags', value: c.tags, label: c.tags === 1 ? 'shared tag' : 'shared tags' });
  if (c.studios)
    stats.push({ key: 'studios', value: c.studios, label: c.studios === 1 ? 'shared studio' : 'shared studios' });
  if (c.staff) stats.push({ key: 'staff', value: c.staff, label: c.staff === 1 ? 'shared staff' : 'shared staff' });
  return stats;
});

// ── Shared staff ──
const sharedStaff = computed(() => {
  if (animeList.value.length < 2) return [];
  const stripEpisodes = (role: string) => role.replace(/\s*\(.*?\)\s*/g, '').trim();
  const allStaff = new Map<string, { id: string; name: string; image?: string; count: number; roles: Set<string> }>();
  for (const anime of animeList.value) {
    for (const s of anime.staff || []) {
      if (!s.staff?.staff_id) continue;
      const id = String(s.staff.staff_id);
      const existing = allStaff.get(id);
      const staffRoles = Array.isArray(s.role) ? s.role.map(stripEpisodes).filter(Boolean) : [];
      if (existing) {
        existing.count++;
        staffRoles.forEach((r: string) => existing.roles.add(r));
      } else {
        const roles = new Set<string>(staffRoles);
        allStaff.set(id, {
          id: s.staff.staff_id,
          name: s.staff.name_en || s.staff.name_ja || 'Unknown',
          image: s.staff.image || undefined,
          count: 1,
          roles,
        });
      }
    }
  }
  return Array.from(allStaff.values())
    .filter(s => s.count >= 2)
    .sort((a, b) => b.count - a.count)
    .map(s => ({ ...s, roles: Array.from(s.roles) }));
});

// ── Favorites ──
const handleToggleFavorite = async (animeId: number | string) => {
  if (!isAuthenticated.value) return;
  await toggleFav(animeId);
};

// ── Connections panel (auto-open once when ≥2 anime; respect user collapse) ──
const connectionsPanel = ref<string[]>([]);
const connectionsAutoOpened = ref(false);
const connectionsUserCollapsed = ref(false);

watch(
  () => animeList.value.length,
  (len, prev) => {
    if (len < 2) {
      // Reset intent when comparison becomes incomplete so a future re-expansion can auto-open again
      connectionsAutoOpened.value = false;
      connectionsUserCollapsed.value = false;
      return;
    }
    if (!connectionsAutoOpened.value && !connectionsUserCollapsed.value && (prev ?? 0) < 2) {
      connectionsPanel.value = ['connections'];
      connectionsAutoOpened.value = true;
    }
  },
);

watch(connectionsPanel, val => {
  if (animeList.value.length < 2) return;
  connectionsUserCollapsed.value = !val.includes('connections');
});

// ── Graph data ──
const graphDataMap = reactive<Record<string, GraphData | null>>({});
const graphLoading = ref(false);

const fetchGraphForAnime = async (id: string) => {
  if (graphDataMap[id] !== undefined) return;
  try {
    const response = await getAnimeGraph(id);
    graphDataMap[id] = response?.success ? response.data : null;
  } catch {
    graphDataMap[id] = null;
  }
};

const animeIdsKey = computed(() => animeList.value.map(a => String(a.anilistId)).join(','));

watch(
  animeIdsKey,
  () => {
    const list = animeList.value;
    if (list.length === 0) {
      graphLoading.value = false;
      return;
    }
    graphLoading.value = true;
    Promise.all(list.map(a => fetchGraphForAnime(String(a.anilistId)))).finally(() => {
      graphLoading.value = false;
    });
  },
  { immediate: true },
);

// ── Relations / Franchise overlap ──
const relationsMap = reactive<Record<string, AnimeRelation[]>>({});
const relationsLoadingMap = reactive<Record<string, boolean>>({});

const fetchRelationsForAnime = async (id: string) => {
  if (relationsMap[id] !== undefined) return;
  relationsLoadingMap[id] = true;
  try {
    const response = await getAnimeRelations(id);
    relationsMap[id] = response?.success ? response.data : [];
  } catch {
    relationsMap[id] = [];
  } finally {
    relationsLoadingMap[id] = false;
  }
};

watch(
  animeIdsKey,
  () => {
    for (const a of animeList.value) {
      fetchRelationsForAnime(String(a.anilistId));
    }
  },
  { immediate: true },
);

interface FranchiseGroup {
  id: string | number;
  name: string;
  members: CompareAnime[];
}

const sharedFranchiseGroups = computed<FranchiseGroup[]>(() => {
  if (animeList.value.length < 2) return [];
  const groups = new Map<string | number, FranchiseGroup>();
  for (const anime of animeList.value) {
    const fr = anime.franchise;
    if (!fr?.id) continue;
    const existing = groups.get(fr.id);
    if (existing) {
      existing.members.push(anime);
    } else {
      groups.set(fr.id, {
        id: fr.id,
        name: fr.title_english || fr.title || fr.title_romaji || 'Franchise',
        members: [anime],
      });
    }
  }
  return Array.from(groups.values()).filter(g => g.members.length >= 2);
});

const animeDisplayTitle = (a: CompareAnime) => a.titleEnglish || a.title || a.titleRomaji || 'Unknown';

const relationsLoading = computed(() => animeList.value.some(a => relationsLoadingMap[String(a.anilistId)]));

// ── Pairwise OP similarity (single batch call) ──
interface PairwiseOpMatch {
  a: CompareAnime;
  b: CompareAnime;
  similarity: number | null;
  sourceOpNumber: number | null;
  targetOpNumber: number | null;
}

const similarityPairs = ref<CompareSimilarOpPair[]>([]);
const similarityLoadingRef = ref(false);
let similarityRequestToken = 0;

const fetchSimilarityForSet = async () => {
  const ids = animeList.value.map(a => a.anilistId);
  const token = ++similarityRequestToken;
  if (ids.length < 2) {
    similarityPairs.value = [];
    similarityLoadingRef.value = false;
    return;
  }
  similarityLoadingRef.value = true;
  try {
    const response = await getCompareSimilarOps(ids);
    if (token !== similarityRequestToken) return;
    similarityPairs.value = response.success && response.data?.pairs ? response.data.pairs : [];
  } catch {
    if (token === similarityRequestToken) similarityPairs.value = [];
  } finally {
    if (token === similarityRequestToken) similarityLoadingRef.value = false;
  }
};

const pastWorkbench = ref(false);
const workbenchSentinel = ref<HTMLElement | null>(null);
let workbenchObserver: IntersectionObserver | null = null;

const similarityVisible = ref(false);
let similarityObserver: IntersectionObserver | null = null;

onMounted(() => {
  if (typeof IntersectionObserver !== 'undefined' && workbenchSentinel.value) {
    workbenchObserver = new IntersectionObserver(
      entries => {
        for (const entry of entries) {
          pastWorkbench.value = !entry.isIntersecting && entry.boundingClientRect.top < 0;
        }
      },
      { threshold: 0 },
    );
    workbenchObserver.observe(workbenchSentinel.value);
  }

  if (typeof IntersectionObserver === 'undefined') {
    similarityVisible.value = true;
    return;
  }
  similarityObserver = new IntersectionObserver(
    entries => {
      for (const entry of entries) {
        if (entry.isIntersecting) {
          similarityVisible.value = true;
          similarityObserver?.disconnect();
          similarityObserver = null;
          break;
        }
      }
    },
    { rootMargin: '400px 0px' },
  );

  const tryObserve = () => {
    const el = document.getElementById('compare-details');
    if (el && similarityObserver) {
      similarityObserver.observe(el);
      return true;
    }
    return false;
  };

  if (!tryObserve()) {
    const stop = watch(
      animeIdsKey,
      () => {
        requestAnimationFrame(() => {
          if (tryObserve()) stop();
        });
      },
      { immediate: true },
    );
  }
});

onBeforeUnmount(() => {
  similarityObserver?.disconnect();
  similarityObserver = null;
  workbenchObserver?.disconnect();
  workbenchObserver = null;
  if (historySaveTimer) {
    clearTimeout(historySaveTimer);
    historySaveTimer = null;
  }
});

watch(
  [animeIdsKey, similarityVisible],
  () => {
    if (!similarityVisible.value) return;
    fetchSimilarityForSet();
  },
  { immediate: true },
);

const similarityLoading = computed(() => similarityLoadingRef.value);

const matchedPairs = computed<(PairwiseOpMatch & { similarity: number })[]>(() => {
  if (animeList.value.length < 2) return [];
  const byId = new Map<string, CompareAnime>();
  for (const a of animeList.value) byId.set(String(a.anilistId), a);

  const out: (PairwiseOpMatch & { similarity: number })[] = [];
  for (const pair of similarityPairs.value) {
    const a = byId.get(String(pair.a));
    const b = byId.get(String(pair.b));
    if (!a || !b) continue;
    out.push({
      a,
      b,
      similarity: pair.similarity,
      sourceOpNumber: pair.aOpNumber,
      targetOpNumber: pair.bOpNumber,
    });
  }
  return out;
});

// ── Radar chart (overlaid) ──
const COMPARE_COLORS = ['#2196F3', '#FF5722', '#4CAF50', '#9C27B0'];

const animeRadarAxes = computed(() => {
  return animeList.value.map(anime => {
    const av = anime.axisVector;
    if (!av || typeof av !== 'object') return { anime, axes: [] };
    const entries = Object.entries(av as Record<string, number>)
      .filter(([, v]) => v !== null && v !== undefined)
      .map(([name, value]) => ({ name, value: value as number, absValue: Math.abs(value as number) }))
      .sort((a, b) => b.absValue - a.absValue)
      .slice(0, 10);
    return { anime, axes: entries.map(e => ({ name: e.name, value: e.value })) };
  });
});

// Unified axis set: axes present in ≥2 anime when comparing multiple, ordered by max abs value
const unifiedRadarAxes = computed(() => {
  const eligible = animeRadarAxes.value.filter(d => d.axes.length >= 3);
  if (eligible.length === 0) return [];

  // Count how many anime have each axis in their full axisVector
  const axisCounts = new Map<string, number>();
  for (const d of eligible) {
    const av = d.anime.axisVector;
    if (!av || typeof av !== 'object') continue;
    for (const name of Object.keys(av)) {
      axisCounts.set(name, (axisCounts.get(name) || 0) + 1);
    }
  }

  // When comparing ≥2 anime, require axis in ≥2; otherwise allow all
  const minCount = eligible.length >= 2 ? 2 : 1;
  const allowed = new Set([...axisCounts.entries()].filter(([, c]) => c >= minCount).map(([n]) => n));

  // Rank by count of anime first, then sum of abs values as tiebreaker
  const axisSumAbs = new Map<string, number>();
  for (const d of eligible) {
    const av = d.anime.axisVector;
    if (!av || typeof av !== 'object') continue;
    for (const [name, value] of Object.entries(av as Record<string, number>)) {
      if (!allowed.has(name) || value == null) continue;
      axisSumAbs.set(name, (axisSumAbs.get(name) || 0) + Math.abs(value));
    }
  }
  return Array.from(axisSumAbs.entries())
    .sort((a, b) => (axisCounts.get(b[0]) || 0) - (axisCounts.get(a[0]) || 0) || b[1] - a[1])
    .slice(0, 10)
    .map(([name]) => name);
});

type RadarId = string | number;
const selectedRadarIds = ref<Set<RadarId>>(new Set());

const toggleRadarSelection = (anilistId: RadarId) => {
  const next = new Set(selectedRadarIds.value);
  if (next.has(anilistId)) next.delete(anilistId);
  else next.add(anilistId);
  selectedRadarIds.value = next;
};

watch(animeIdsKey, () => {
  const valid = new Set<RadarId>(animeList.value.map(a => a.anilistId));
  const filtered = new Set<RadarId>();
  for (const id of selectedRadarIds.value) if (valid.has(id)) filtered.add(id);
  if (filtered.size !== selectedRadarIds.value.size) selectedRadarIds.value = filtered;
});

const radarDatasets = computed(() => {
  const hasSelection = selectedRadarIds.value.size > 0;
  return animeRadarAxes.value
    .filter(d => d.axes.length >= 3)
    .map((d, idx) => {
      const fullVector = d.anime.axisVector || {};
      const id = d.anime.anilistId;
      return {
        anilistId: id,
        label: d.anime.titleEnglish || d.anime.title || d.anime.titleRomaji || 'Unknown',
        color: COMPARE_COLORS[idx % COMPARE_COLORS.length],
        values: unifiedRadarAxes.value.map(name => fullVector[name] ?? null),
        dimmed: hasSelection && !selectedRadarIds.value.has(id),
      };
    });
});

const hasRadarData = computed(() => radarDatasets.value.length >= 1 && unifiedRadarAxes.value.length >= 3);

const hasSimilarityData = computed(() => hasRadarData.value || matchedPairs.value.length > 0);

// ── Persist comparisons to local history ──
let historySaveTimer: ReturnType<typeof setTimeout> | null = null;
watch(animeIdsKey, () => {
  if (historySaveTimer) clearTimeout(historySaveTimer);
  if (animeList.value.length < 2) return;
  historySaveTimer = setTimeout(() => {
    const list = animeList.value;
    saveComparison({
      ids: list.map(a => a.anilistId),
      titles: list.map(a => a.titleEnglish || a.title || a.titleRomaji || 'Unknown'),
      covers: list.map(a => a.coverImage_large || a.coverImage || undefined),
    });
    refreshRecentComparisons();
  }, 1500);
});

const loadRecent = async (entry: CompareHistoryEntry) => {
  if (animeList.value.length > 0) animeList.value = [];
  await loadIds(entry.ids);
  syncUrlParams();
};

const removeRecent = (entry: CompareHistoryEntry) => {
  removeComparison(entry.ids);
  refreshRecentComparisons();
};
</script>

<!-- CompareRow inline component -->
<script lang="ts">
import { defineComponent, h } from 'vue';
import { VIcon } from 'vuetify/components';

const CompareRow = defineComponent({
  name: 'CompareRow',
  props: {
    label: { type: String, required: true },
    icon: { type: String, required: true },
  },
  setup(props, { slots }) {
    return () =>
      h('div', { class: 'compare-row', style: { display: 'contents' } }, [
        h('div', { class: 'compare-label-cell' }, [
          h(VIcon, { size: '18', color: 'primary', class: 'mr-2' }, () => props.icon),
          h('span', { class: 'compare-label' }, props.label),
        ]),
        slots.default?.(),
      ]);
  },
});

export { CompareRow };
</script>

<style scoped>
.compare-workbench {
  display: grid;
  gap: 14px;
  padding: 20px 22px;
  border: 1px solid rgba(99, 70, 43, 0.08);
  border-radius: var(--radius-lg);
  background: linear-gradient(180deg, rgba(251, 248, 242, 0.9), rgba(248, 244, 238, 0.86));
}

.compare-workbench__search {
  max-width: 640px;
  width: 100%;
  margin: 0 auto;
}

.compare-overview-card {
  position: relative;
  padding: 22px 26px;
  border: 1px solid rgba(99, 70, 43, 0.08);
  border-radius: var(--radius-lg);
  background:
    radial-gradient(circle at 0% 0%, rgba(var(--color-primary-rgb, 141, 112, 80), 0.08), transparent 55%),
    radial-gradient(circle at 100% 100%, rgba(var(--color-primary-rgb, 141, 112, 80), 0.05), transparent 55%),
    linear-gradient(180deg, rgba(252, 249, 244, 0.96), rgba(248, 244, 238, 0.9));
  overflow: hidden;
}

.compare-overview-card__title {
  margin-bottom: 4px;
}

.compare-overview-card__relations {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-bottom: 16px;
}

.compare-overview-card__relation {
  display: flex;
  align-items: baseline;
  gap: 8px;
  font-size: 0.9rem;
  color: var(--color-text-muted, rgba(0, 0, 0, 0.7));
  line-height: 1.5;
}

.compare-overview-card__relation-label {
  font-weight: 600;
  color: var(--color-text);
  margin-right: 6px;
}

.compare-overview-card__relation-name {
  color: var(--color-primary);
  font-weight: 500;
}

.compare-overview-card__relation-member {
  font-weight: 500;
}

.compare-overview-card__relation-icon {
  flex-shrink: 0;
}

.compare-overview-card__relation-text {
  display: inline;
}

.compare-overview-card__relation-separator {
  margin: 0 6px;
  opacity: 0.5;
}

.compare-overview-card__relation-link {
  color: var(--color-primary);
  text-decoration: none;
  font-weight: 500;
  transition: color 0.15s;
}

.compare-overview-card__relation-link:hover {
  text-decoration: underline;
}

.compare-overview-card__relation-type {
  font-weight: 400;
  opacity: 0.7;
}

.compare-overview-card__empty {
  line-height: 1.5;
  padding: 4px 0;
}

.compare-stat-row {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(120px, 1fr));
  gap: 18px;
}

.compare-stat {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 2px;
  padding: 12px 8px;
  border-radius: var(--radius-md, 8px);
  background: rgba(255, 255, 255, 0.6);
  border: 1px solid rgba(99, 70, 43, 0.06);
}

.compare-stat__value {
  font-size: 2rem;
  font-weight: 700;
  line-height: 1.1;
  color: var(--color-primary);
  font-variant-numeric: tabular-nums;
}

.compare-stat__label {
  font-size: 0.75rem;
  font-weight: 500;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--color-text-muted, rgba(0, 0, 0, 0.6));
  text-align: center;
}

.compare-chip-filter {
  flex-shrink: 0;
}

.compare-jump-nav {
  display: flex;
  justify-content: center;
  flex-wrap: wrap;
  gap: 4px;
  padding: 4px;
  border-radius: 999px;
  background: rgba(141, 112, 80, 0.06);
}

.compare-jump-nav--floating {
  position: sticky;
  top: 72px;
  z-index: 3;
  width: fit-content;
  max-width: 100%;
  margin: 0 auto 12px;
  padding: 6px 10px;
  background: rgba(255, 255, 255, 0.92);
  border: 1px solid rgba(99, 70, 43, 0.1);
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.06);
  backdrop-filter: blur(6px);
}

.compare-jump-nav-fade-enter-active,
.compare-jump-nav-fade-leave-active {
  transition:
    opacity 0.2s,
    transform 0.2s;
}

.compare-jump-nav-fade-enter-from,
.compare-jump-nav-fade-leave-to {
  opacity: 0;
  transform: translateY(-6px);
}

.compare-workbench-sentinel {
  height: 1px;
  width: 100%;
  margin-top: -1px;
}

.compare-similarity-card,
.compare-details-card {
  padding: 18px 18px 10px;
  border: 1px solid rgba(99, 70, 43, 0.08);
  border-radius: var(--radius-lg);
  background: rgba(255, 255, 255, 0.9);
}

.compare-connections-panel :deep(.v-expansion-panel),
.compare-connections-panel :deep(.v-expansion-panel__shadow) {
  border-radius: var(--radius-lg);
}

.compare-section-heading {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 14px;
}

.compare-section-heading--subtle {
  margin-top: 4px;
}

.compare-similarity-card__chart {
  display: grid;
  gap: 18px;
  margin-bottom: 22px;
  padding: 8px 0 4px;
}

.compare-similarity-card__chart :deep(.radar-chart-container) {
  width: 100%;
}

.compare-legend {
  display: flex;
  flex-wrap: wrap;
  justify-content: center;
  gap: 12px;
}

.compare-legend__item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: 999px;
  background: transparent;
  border: 1px solid transparent;
  cursor: pointer;
  color: inherit;
  font: inherit;
  transition:
    background 0.15s ease,
    border-color 0.15s ease,
    opacity 0.2s ease;
}

.compare-legend__item:hover {
  background: rgba(125, 125, 125, 0.12);
}

.compare-legend__item--selected {
  border-color: var(--color-primary);
  background: rgba(125, 125, 125, 0.08);
}

.compare-legend__item--dimmed {
  opacity: 0.4;
}

.compare-legend__clear {
  background: transparent;
  border: none;
  cursor: pointer;
  color: var(--color-primary);
  padding: 4px 8px;
  font: inherit;
}

.compare-legend__clear:hover {
  text-decoration: underline;
}

/* ── Grid Layout ── */
.compare-grid {
  display: grid;
  justify-content: center;
  overflow-x: auto;
  -webkit-overflow-scrolling: touch;
}

.compare-label-cell {
  display: flex;
  align-items: first baseline;
  padding: 12px 16px;
  border-bottom: 1px solid var(--color-primary-muted);
  position: sticky;
  left: 0;
  z-index: 1;
  background: rgba(255, 255, 255, 0.95);
  backdrop-filter: blur(4px);
}

.compare-label {
  font-size: 0.85rem;
  font-weight: 600;
  color: var(--color-text);
  white-space: nowrap;
}

.compare-section {
  scroll-margin-top: 128px;
}

.compare-cell {
  padding: 12px 16px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  text-align: center;
  gap: 4px;
  border-bottom: 1px solid var(--color-primary-muted);
}

/* ── Header Cells ── */
.compare-header-label,
.compare-header-cell {
  border-bottom: 2px solid var(--color-primary-muted);
}

.compare-header-cell {
  flex-direction: column;
  align-items: center;
  text-align: center;
  padding: 16px;
}

.compare-relationship-cell {
  grid-column: 2 / -1;
}

.compare-cover-wrapper {
  position: relative;
  width: 140px;
}

.compare-remove-btn {
  position: absolute;
  top: 4px;
  right: 4px;
  z-index: 2;
  opacity: 0.55;
  transition: opacity var(--transition-fast, 0.2s);
}

.compare-cover-wrapper:hover .compare-remove-btn,
.compare-remove-btn:hover,
.compare-remove-btn:focus-visible {
  opacity: 1;
}

.compare-cover-img {
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-sm, 0 2px 6px rgba(0, 0, 0, 0.15));
}

.compare-title-link {
  text-decoration: none;
  color: inherit;
}

.compare-title-link:hover .compare-title {
  color: var(--color-primary);
}

.compare-title {
  transition: color 0.2s;
  line-height: 1.3;
  min-height: 0;
  overflow-wrap: anywhere;
  word-break: break-word;
}

/* ── Responsive (compact = Vuetify's <lg / <960px — phones + tablets) ── */
@media (max-width: 959.98px) {
  .compare-jump-nav {
    justify-content: flex-start;
    overflow-x: auto;
  }

  .compare-grid {
    scroll-snap-type: x mandatory;
    scroll-padding-left: 96px;
    justify-content: start;
  }

  .compare-grid > .compare-cell,
  .compare-grid > .compare-header-cell {
    scroll-snap-align: start;
  }

  .compare-label-cell {
    padding: 8px 10px;
  }

  .compare-label {
    font-size: 0.75rem;
  }

  .compare-cell {
    padding: 8px 10px;
    font-size: 0.85rem;
  }

  .compare-similarity-card,
  .compare-details-card {
    padding: 14px 10px 8px;
  }
}

/* ── Phone-only tweaks (<600px) ── */
@media (max-width: 599.98px) {
  .compare-cover-wrapper {
    width: 100px;
  }

  .compare-remove-btn,
  .compare-fav-btn {
    opacity: 1;
  }

  .compare-workbench {
    padding: 14px;
  }
}

/* ── Favorites button ── */
.compare-fav-btn {
  position: absolute;
  top: 4px;
  left: 4px;
  z-index: 2;
  opacity: 0.55;
  transition: opacity var(--transition-fast, 0.2s);
}

.compare-cover-wrapper:hover .compare-fav-btn,
.compare-fav-btn:hover,
.compare-fav-btn:focus-visible {
  opacity: 1;
}

/* ── Relationship row (spans full width) ── */
.compare-relationship-cell {
  flex: 1 1 auto;
  max-width: none;
}

/* ── Pairwise similarity ── */
.pairwise-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
}

.pairwise-card {
  display: flex;
  flex-direction: column;
  align-items: center;
  padding: 16px;
  border-radius: var(--radius-md, 8px);
  background: rgba(var(--color-surface-rgb), 0.2);
  min-width: 240px;
  flex: 1;
}

.pairwise-pair {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  justify-content: center;
}

.pairwise-anime {
  display: flex;
  align-items: center;
  gap: 8px;
  text-decoration: none;
  color: inherit;
}

.pairwise-anime:hover .pairwise-name {
  color: var(--color-primary);
}

.pairwise-name {
  max-width: 120px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition: color 0.2s;
}

.pairwise-op-link {
  color: var(--color-primary);
  text-decoration: none;
  font-weight: 500;
}

.pairwise-op-link:hover {
  text-decoration: underline;
}

/* ── Empty state + recent comparisons ── */
.compare-empty {
  display: flex;
  flex-direction: column;
  gap: 32px;
  padding: 32px 0 16px;
}

.compare-empty__hero {
  text-align: center;
}

.compare-empty__recent {
  max-width: 960px;
  width: 100%;
  margin: 0 auto;
}

.compare-recent-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: 12px;
}

.compare-recent-card {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px;
  border: 1px solid rgba(99, 70, 43, 0.1);
  border-radius: var(--radius-md, 8px);
  background: rgba(255, 255, 255, 0.85);
  text-align: left;
  cursor: pointer;
  transition:
    border-color 0.18s,
    box-shadow 0.18s,
    transform 0.18s;
  font: inherit;
  color: inherit;
}

.compare-recent-card:hover {
  border-color: var(--color-primary);
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.08);
  transform: translateY(-1px);
}

.compare-recent-card__remove {
  position: absolute;
  top: 6px;
  right: 6px;
  z-index: 2;
  opacity: 0;
  transition: opacity 0.18s;
}

.compare-recent-card:hover .compare-recent-card__remove {
  opacity: 1;
}

.compare-recent-card__covers {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 4px;
}

.compare-recent-card__cover {
  aspect-ratio: 0.7;
  border-radius: 4px;
  background-color: rgba(0, 0, 0, 0.05);
  background-size: cover;
  background-position: center;
  display: flex;
  align-items: center;
  justify-content: center;
}

.compare-recent-card__titles {
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
  line-height: 1.35;
}

@media (hover: none), (max-width: 959.98px) {
  .compare-recent-card__remove {
    opacity: 1;
  }
}

/* ── Radar legend ── */
.radar-legend-dot {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  flex-shrink: 0;
}
</style>
