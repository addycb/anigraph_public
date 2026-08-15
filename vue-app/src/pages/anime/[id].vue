<template>
  <v-app>
    <AppBar clickable-title />

    <v-main>
      <!-- Loading State -->
      <v-container v-if="loading" class="text-center py-12">
        <v-progress-circular indeterminate color="primary" size="64" />
        <p class="text-h6 mt-4">Loading anime details...</p>
      </v-container>

      <!-- Error State -->
      <v-container v-else-if="error" class="text-center py-12">
        <v-icon size="64" color="error">mdi-alert-circle</v-icon>
        <p class="text-h6 mt-4">{{ error }}</p>
        <v-btn color="primary" class="mt-4" to="/"> Return Home </v-btn>
      </v-container>

      <!-- Main Content -->
      <v-container v-else-if="anime" fluid class="anime-detail-container">
        <!-- Sticky Jump Nav (appears on scroll) -->
        <transition name="nav-slide">
          <div v-if="showStickyNav && !searchMode" class="sticky-jump-nav">
            <div class="jump-nav-inner">
              <a href="#hero" class="jump-link" @click.prevent="scrollToSection('hero')">Overview</a>
              <a href="#model-picks" class="jump-link" @click.prevent="scrollToSection('model-picks')">Next</a>
              <a
                v-if="relatedWatchPath.length > 0"
                href="#related-works"
                class="jump-link"
                @click.prevent="scrollToSection('related-works')"
                >Related</a
              >
              <v-btn size="small" variant="tonal" color="primary" class="ml-2" @click="searchMode = true">
                <v-icon start size="16">mdi-magnify</v-icon>
                Search
              </v-btn>
            </div>
          </div>
        </transition>

        <!-- Search Mode Toggle (visible when in search mode) -->
        <div v-if="searchMode" class="search-mode-header mb-4">
          <v-btn variant="text" class="mr-3" @click="searchMode = false">
            <v-icon start>mdi-arrow-left</v-icon>
            Back to Overview
          </v-btn>
          <h2 class="text-h6">Search by "{{ displayTitle }}" attributes</h2>
        </div>

        <!-- ==================== SEARCH MODE ==================== -->
        <div v-show="searchMode" class="search-mode-content">
          <!-- Quick Add from Current Anime -->
          <div class="d-flex align-center justify-space-between mb-3">
            <div class="d-flex gap-2 align-center">
              <v-chip v-if="loadingSearchCounts" color="info" size="small" variant="tonal">
                <v-progress-circular indeterminate size="16" width="2" class="mr-2" />
                Updating counts...
              </v-chip>
            </div>
          </div>

          <!-- Exclude Related Works Option -->
          <div v-if="relations.length > 0 || (anime.franchise && anime.franchise.id)" class="mb-3">
            <v-checkbox
              v-model="excludeRelatedWorks"
              color="primary"
              hide-details
              density="compact"
              :label="
                anime.franchise && anime.franchise.id ? 'Exclude franchise & related works' : 'Exclude related works'
              "
            />
          </div>

          <!-- Studios -->
          <div v-if="namedStudios.length > 0" class="mb-3">
            <h4 class="text-subtitle-2 text-medium-emphasis mb-2">Studios</h4>
            <v-chip
              v-for="studio in namedStudios"
              :key="studio.name"
              size="default"
              class="mr-1 mb-1 cursor-pointer"
              :disabled="
                loadingSearchCounts ||
                searchFilters.studios.includes(studio.name) ||
                searchFilterCounts.studios[studio.name] === 0
              "
              @click="addSearchFilter('studio', studio.name)"
            >
              <v-icon start size="large">mdi-plus-circle</v-icon>
              {{ studio.name }}
              <span
                v-if="!loadingSearchCounts && searchFilterCounts.studios[studio.name] !== undefined"
                class="ml-2 text-caption font-weight-bold"
              >
                ({{ searchFilterCounts.studios[studio.name] }})
              </span>
            </v-chip>
          </div>

          <!-- Genres -->
          <div v-if="filteredGenres.length > 0" class="mb-3">
            <h4 class="text-subtitle-2 text-medium-emphasis mb-2">Genres</h4>
            <v-chip
              v-for="genre in filteredGenres"
              :key="genre"
              size="default"
              variant="outlined"
              class="mr-1 mb-1 cursor-pointer"
              :disabled="
                loadingSearchCounts || searchFilters.genres.includes(genre) || searchFilterCounts.genres[genre] === 0
              "
              @click="addSearchFilter('genre', genre)"
            >
              <v-icon start size="large">mdi-plus-circle</v-icon>
              {{ genre }}
              <span
                v-if="!loadingSearchCounts && searchFilterCounts.genres[genre] !== undefined"
                class="ml-2 text-caption font-weight-bold"
              >
                ({{ searchFilterCounts.genres[genre] }})
              </span>
            </v-chip>
          </div>

          <!-- Tags -->
          <div v-if="anime.tags && topTags.length > 0" class="mb-3">
            <div class="d-flex align-center justify-space-between mb-2">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-0">Tags</h4>
              <v-btn
                v-if="topTags.length > 10"
                variant="text"
                size="x-small"
                @click="showAllSearchTags = !showAllSearchTags"
              >
                {{ showAllSearchTags ? 'Show Less' : `Show More (${topTags.length - 10})` }}
              </v-btn>
            </div>
            <v-chip
              v-for="tag in displayedSearchTags"
              :key="tag.name"
              size="default"
              variant="tonal"
              class="mr-1 mb-1 cursor-pointer"
              :disabled="
                loadingSearchCounts || searchFilters.tags.includes(tag.name) || searchFilterCounts.tags[tag.name] === 0
              "
              @click="addSearchFilter('tag', tag.name)"
            >
              <v-icon start size="large">mdi-plus-circle</v-icon>
              {{ tag.name }}
              <span
                v-if="!loadingSearchCounts && searchFilterCounts.tags[tag.name] !== undefined"
                class="ml-2 text-caption font-weight-bold"
              >
                ({{ searchFilterCounts.tags[tag.name] }})
              </span>
            </v-chip>
          </div>

          <v-divider class="my-4" />

          <!-- Active Filters -->
          <div v-if="hasSearchFilters" class="mb-4">
            <h3 class="text-subtitle-1 font-weight-bold mb-3">Active Filters</h3>
            <div class="d-flex flex-wrap gap-2">
              <v-chip
                v-for="studio in searchFilters.studios"
                :key="`studio-${studio}`"
                closable
                color="primary"
                variant="flat"
                @click:close="removeSearchFilter('studio', studio)"
              >
                <v-icon start>mdi-domain</v-icon>
                {{ studio }}
              </v-chip>
              <v-chip
                v-for="genre in searchFilters.genres"
                :key="`genre-${genre}`"
                closable
                color="secondary"
                variant="flat"
                @click:close="removeSearchFilter('genre', genre)"
              >
                <v-icon start>mdi-tag</v-icon>
                {{ genre }}
              </v-chip>
              <v-chip
                v-for="tag in searchFilters.tags"
                :key="`tag-${tag}`"
                closable
                color="accent"
                variant="flat"
                @click:close="removeSearchFilter('tag', tag)"
              >
                <v-icon start>mdi-label</v-icon>
                {{ tag }}
              </v-chip>
              <v-btn variant="outlined" size="small" class="ml-2" @click="clearSearchFilters"> Clear All </v-btn>
            </div>
          </div>

          <v-divider v-if="hasSearchFilters" class="my-4" />

          <!-- Search Results Header -->
          <div v-if="hasSearchFilters && !searchLoading">
            <h2 class="text-h6 font-weight-bold mb-2">Search Results</h2>
            <p class="text-body-2 text-medium-emphasis mb-4">{{ searchTotal }} items found</p>
          </div>

          <!-- Loading State -->
          <div v-if="searchLoading" class="text-center py-12">
            <v-progress-circular indeterminate color="primary" size="64" />
            <p class="text-h6 mt-4">Searching...</p>
          </div>

          <!-- Search Results Grid -->
          <v-row v-else-if="searchResults.length > 0" class="mt-4">
            <v-col v-for="result in searchResults" :key="result.anilistId" cols="12" sm="6" md="4" lg="2">
              <AnimeCard :anime="result" />
            </v-col>
          </v-row>

          <!-- No Results -->
          <div v-else-if="hasSearchFilters && !searchLoading" class="text-center py-12">
            <v-icon size="64" color="grey">mdi-emoticon-sad-outline</v-icon>
            <p class="text-h6 mt-4">No items found</p>
            <p class="text-body-1 text-medium-emphasis">Try adjusting your filters to find more results</p>
          </div>

          <!-- Initial State -->
          <div v-else-if="!hasSearchFilters && !searchLoading" class="text-center py-12">
            <v-icon size="64" color="grey">mdi-filter-variant</v-icon>
            <p class="text-h6 mt-4">Advanced Anime Search</p>
            <p class="text-body-1 text-medium-emphasis">
              Click the + icon next to studios, genres, or tags above to add them to your search
            </p>
          </div>

          <!-- Pagination -->
          <v-row v-if="searchResults.length > 0 && !searchLoading" class="mt-4">
            <v-col cols="12" class="d-flex justify-center align-center flex-column">
              <v-pagination
                v-model="searchPage"
                :length="searchTotalPages"
                :total-visible="paginationVisible"
                @update:model-value="() => performTabSearch(false)"
              />
            </v-col>
          </v-row>
        </div>

        <!-- ==================== SCROLL SECTIONS ==================== -->
        <div v-show="!searchMode" class="scroll-sections">
          <!-- Section 1: Hero -->
          <div id="hero" ref="heroRef">
            <AnimeHero
              :anime="anime"
              :is-favorited="isFavorited"
              :filtered-genres="filteredGenres"
              :similar-by-options="similarByOptions"
              :has-studio-context="studioContextVisible"
              :force-details-expanded="heroDetailsExpandedOverride"
              :force-tone-graph="heroToneGraphOverride"
              @toggle-favorite="toggleFavorite"
              @add-to-search="addToSearch"
              @open-similar-view="openSimilarByView"
            />
          </div>

          <section
            v-if="selectedSimilarByView"
            id="similar-by-window"
            ref="similarByWindowRef"
            class="similar-by-window"
          >
            <div class="similar-by-window__header">
              <div>
                <p class="section-kicker mb-2">Similar by</p>
                <h2 class="text-h5 mb-0">{{ activeSimilarByLabel }}</h2>
              </div>
              <v-btn
                icon
                variant="text"
                size="small"
                class="similar-by-window__close"
                @click="selectedSimilarByView = null"
              >
                <v-icon size="20">mdi-close</v-icon>
              </v-btn>
            </div>

            <div v-if="selectedSimilarByView === 'graph'" class="similar-by-window__body">
              <div class="graph-visualization-wrapper" :class="{ 'graph-loading': !graphVisualizationMounted }">
                <GraphVisualization
                  :anime-id="`${anime.anilistId}`"
                  :staff="anime.staff"
                  :relations="relations"
                  :initial-graph-data="initialGraphData"
                  :anime-data="anime"
                  :show-recommendations="true"
                  :hide-platform-recommendations="true"
                  :initial-graph-open="true"
                  default-recommendation-mode="filtered"
                  @vue:mounted="graphVisualizationMounted = true"
                />
              </div>
            </div>

            <div v-else-if="selectedSimilarByView === 'similar-ops'" class="similar-by-window__body">
              <div class="advanced-section-header">
                <div class="d-flex align-center flex-wrap w-100" style="gap: 8px">
                  <h3 class="text-subtitle-1 font-weight-bold mb-0">Openings with a similar vibe</h3>
                  <div v-if="opCount > 1" class="similar-op-toggle-wrap" @click.stop @pointerdown.stop>
                    <v-btn-toggle v-model="selectedOp" mandatory density="compact" class="similar-op-toggle">
                      <v-btn v-for="op in availableOps" :key="op" :value="op" size="small"> OP{{ op }} </v-btn>
                    </v-btn-toggle>
                  </div>
                  <a
                    v-if="selectedAnimeOpTitle"
                    :href="`https://v.animethemes.moe/${selectedAnimeOpTitle}.webm`"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="similar-op-link text-body-2"
                    @click.stop
                  >
                    <v-icon size="16" class="flex-shrink-0" style="vertical-align: middle"
                      >mdi-play-circle-outline</v-icon
                    >
                    <span>Watch this anime's OP{{ selectedOp }}</span>
                  </a>
                </div>
              </div>
              <div v-if="!similarOpsLoading && similarOps.length === 0" class="text-center py-6 text-medium-emphasis">
                No similar openings found for OP{{ selectedOp }}.
              </div>
              <div v-else class="similar-ops-grid-shell">
                <v-row v-if="similarOpsLoading && similarOps.length === 0">
                  <v-col
                    v-for="n in 6"
                    :key="`similar-op-window-skeleton-${n}`"
                    cols="6"
                    sm="4"
                    md="3"
                    lg="2"
                    class="similar-op-col"
                  >
                    <div class="similar-op-skeleton-card"></div>
                  </v-col>
                </v-row>
                <v-row v-else>
                  <v-col
                    v-for="op in similarOps"
                    :key="`window-${op.anilistId}-${op.similarOpNumber}`"
                    cols="6"
                    sm="4"
                    md="3"
                    lg="2"
                    class="similar-op-col"
                  >
                    <AnimeCard
                      :anime="{
                        anilistId: op.anilistId,
                        title: op.title,
                        coverImage_extraLarge: op.coverImage_extraLarge,
                        coverImage_large: op.coverImage_large,
                        averageScore: op.averageScore,
                        format: op.format,
                        seasonYear: op.seasonYear,
                        description: op.description,
                      }"
                      reserve-metadata-space
                    />
                    <a
                      v-if="op.similarTitleOp"
                      :href="`https://v.animethemes.moe/${op.similarTitleOp}.webm`"
                      target="_blank"
                      rel="noopener noreferrer"
                      class="similar-op-link similar-op-footer"
                      @click.stop
                    >
                      <v-icon size="14">mdi-play-circle-outline</v-icon>
                      OP{{ op.similarOpNumber }}
                    </a>
                  </v-col>
                </v-row>
                <div v-if="similarOpsLoading && similarOps.length > 0" class="similar-ops-loading-overlay">
                  <v-progress-circular indeterminate color="primary" size="32" />
                </div>
                <v-row v-if="similarOpsTotalPages > 1" class="mt-4">
                  <v-col cols="12" class="d-flex justify-center align-center flex-column">
                    <v-pagination
                      v-model="similarOpsPage"
                      :length="similarOpsTotalPages"
                      :total-visible="paginationVisibleSmall"
                    />
                  </v-col>
                </v-row>
              </div>
            </div>

            <div v-else-if="selectedSimilarByView === 'studio-context'" class="similar-by-window__body">
              <StudioContextSection :anime="anime" start-open />
            </div>

            <div v-else-if="selectedSimilarByView === 'similar-anime'" class="similar-by-window__body">
              <div class="advanced-section-header">
                <h3 class="text-subtitle-1 font-weight-bold mb-0">Review-language matches</h3>
              </div>
              <v-row>
                <v-col
                  v-for="sim in displayedSimilarAnime"
                  :key="`window-sim-${sim.anilistId}`"
                  cols="6"
                  sm="4"
                  md="3"
                  lg="2"
                  class="similar-op-col"
                >
                  <AnimeCard :anime="sim" reserve-metadata-space />
                  <div class="similar-op-footer text-caption text-medium-emphasis">
                    {{ Math.round((sim.similarity ?? 0) * 100) }}% match
                  </div>
                </v-col>
                <v-col
                  v-for="n in similarAnimePageSize - displayedSimilarAnime.length"
                  :key="`window-sim-placeholder-${n}`"
                  cols="6"
                  sm="4"
                  md="3"
                  lg="2"
                  class="similar-op-col"
                  style="visibility: hidden"
                >
                  <div class="anime-card-placeholder"></div>
                </v-col>
              </v-row>
              <v-row v-if="similarAnimeTotalPages > 1" class="mt-4">
                <v-col cols="12" class="d-flex justify-center align-center flex-column">
                  <v-pagination
                    v-model="similarAnimePage"
                    :length="similarAnimeTotalPages"
                    :total-visible="paginationVisibleSmall"
                  />
                </v-col>
              </v-row>
            </div>
          </section>

          <div id="model-picks" class="scroll-section">
            <ModelPicksSection ref="modelPicksRef" :anime-id="anime.anilistId" />
          </div>

          <div v-if="showFallbackRecs" id="fallback-recs" class="scroll-section">
            <RecommendationsSection :anime-id="anime.anilistId" :format="anime.format" />
          </div>

          <section v-if="relatedWatchPath.length > 0" id="related-works" class="franchise-path-card scroll-section">
            <div class="section-header-row">
              <div>
                <p class="section-kicker mb-2">Franchise path</p>
                <h2 class="text-h5 mb-2">Continue through related entries</h2>
                <p class="text-body-2 text-medium-emphasis mb-0">Prequels, sequels, and other related entries.</p>
              </div>
              <v-btn
                v-if="anime.franchise && anime.franchise.id"
                :to="`/franchise/${encodeURIComponent(anime.franchise.id)}`"
                variant="tonal"
                color="primary"
              >
                <v-icon start size="18">mdi-family-tree</v-icon>
                View Franchise
              </v-btn>
            </div>

            <div class="related-works-grid">
              <div v-for="rel in relatedWatchPath" :key="`rel-${rel.anilistId}`" class="related-work-item">
                <AnimeCard :anime="relationCardAnime(rel)" reserve-metadata-space />
                <div class="relation-meta">
                  <span class="relation-pill">{{ formatRelationType(rel.relationType || '') }}</span>
                </div>
              </div>
            </div>
          </section>
        </div>

        <!-- Banner Fullscreen Overlay -->
        <transition name="banner-fade">
          <div v-if="bannerExpanded" class="banner-overlay" @click="bannerExpanded = false">
            <v-btn icon class="banner-overlay-close" variant="flat" @click.stop="bannerExpanded = false">
              <v-icon size="28" color="white">mdi-close</v-icon>
            </v-btn>
            <img
              :src="anime.bannerImage || undefined"
              class="banner-overlay-img"
              draggable="false"
              @click.stop="bannerExpanded = false"
            />
          </div>
        </transition>
      </v-container>
    </v-main>
    <Snackbar />
  </v-app>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount, nextTick, watchEffect } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { useDisplay } from 'vuetify';
import {
  getAnimeById,
  getAnimeGraph,
  getAnimeRelations,
  getAnimeSimilar,
  getAnimeSimilarOps,
  type ApiResponse,
} from '~/utils/api';
import { useSettings } from '~/composables/useSettings';
import { useAuth } from '~/composables/useAuth';
import { useLoginRequired } from '~/composables/useLoginRequired';
import { useFavorites } from '~/composables/useFavorites';
import { useKeyboardShortcuts } from '~/composables/useKeyboardShortcuts';
import { usePendingAction } from '~/composables/usePendingAction';
import { useSnackbar } from '~/composables/useSnackbar';
import { useAnimeSearch } from '~/composables/useAnimeSearch';
import Snackbar from '~/components/Snackbar.vue';
import AnimeHero from '~/components/AnimeHero.vue';
import ModelPicksSection from '~/components/ModelPicksSection.vue';
import RecommendationsSection from '~/components/RecommendationsSection.vue';
import StudioContextSection from '~/components/StudioContextSection.vue';
import type { AnimeRelation, NamedItem, RankedTag } from '~/types/entities';
import type { AnimeDetailResponse, SimilarAnimeResponse, SimilarOpsPayload } from '~/types/api';
import type { GraphData } from '~/types/graph';
import { filterAdultGenres } from '~/utils/contentFilters';

const { smAndUp } = useDisplay();
const paginationVisible = computed(() => (smAndUp.value ? 7 : 4));
const paginationVisibleSmall = computed(() => (smAndUp.value ? 5 : 3));
const route = useRoute();
const router = useRouter();
const { includeAdult } = useSettings();
const { isAuthenticated } = useAuth();
const { requireLogin } = useLoginRequired();
const {
  fetchFavorites,
  isFavorited: checkIsFavorited,
  toggleFavorite: toggleFavoriteCache,
  addFavorite,
} = useFavorites();
const { retrieve: retrievePendingAction, clear: clearPendingAction } = usePendingAction();
const snackbar = useSnackbar();
const animeId = computed(() => route.params.id as string);

// ── Recommendation fallback ──
const modelPicksRef = ref<InstanceType<typeof ModelPicksSection> | null>(null);
const showFallbackRecs = computed(() => {
  const model = modelPicksRef.value;
  if (!model) return false;
  if (model.loading) return false;
  return !model.hasAnyItems;
});

// ── Data Fetching ──
const animeResponse = ref<ApiResponse<AnimeDetailResponse> | null>(null);
const animeLoading = ref(true);
const fetchError = ref<Error | null>(null);
const graphResponse = ref<ApiResponse<GraphData> | null>(null);
const relationsResponse = ref<ApiResponse<AnimeRelation[]> | null>(null);
const relationsLoading = ref(true);

const fetchAnimeData = async () => {
  animeLoading.value = true;
  fetchError.value = null;
  try {
    animeResponse.value = await getAnimeById<AnimeDetailResponse>(animeId.value);
  } catch (e: unknown) {
    fetchError.value = e instanceof Error ? e : new Error('Failed to load anime');
  } finally {
    animeLoading.value = false;
  }
};

const fetchGraphData = async () => {
  try {
    graphResponse.value = await getAnimeGraph(animeId.value);
  } catch (e) {
    console.error('Error fetching graph data:', e);
  }
};

const fetchRelationsData = async () => {
  relationsLoading.value = true;
  try {
    relationsResponse.value = await getAnimeRelations(animeId.value);
  } catch (e) {
    console.error('Error fetching relations:', e);
  } finally {
    relationsLoading.value = false;
  }
};

// Similar anime (description vector cosine similarity)
const similarResponse = ref<ApiResponse<SimilarAnimeResponse[]> | null>(null);
const similarLoading = ref(false);
const similarOpsResponse = ref<ApiResponse<SimilarOpsPayload> | null>(null);
const similarOpsLoading = ref(false);
const similarOpsCache = ref<Record<number, ApiResponse<SimilarOpsPayload>>>({});

const fetchSimilarData = async () => {
  similarLoading.value = true;
  try {
    similarResponse.value = await getAnimeSimilar(animeId.value);
  } catch (e) {
    console.error('Error fetching similar anime:', e);
  } finally {
    similarLoading.value = false;
  }
};

const fetchSimilarOpsData = async (page = 1) => {
  if ((anime.value?.opCount || 0) < 1) return;
  if (similarOpsCache.value[page]) {
    similarOpsResponse.value = similarOpsCache.value[page];
    return;
  }
  const fetchAnimeId = animeId.value;
  similarOpsLoading.value = true;
  try {
    const response = await getAnimeSimilarOps(fetchAnimeId, page);
    if (animeId.value !== fetchAnimeId) return;
    if (response?.success) {
      similarOpsCache.value = {
        ...similarOpsCache.value,
        [page]: response,
      };
      similarOpsResponse.value = response;
    }
  } catch (e) {
    console.error('Error fetching similar ops:', e);
  } finally {
    similarOpsLoading.value = false;
  }
};

const anime = computed(() => (animeResponse.value?.success ? animeResponse.value.data : null));
const loading = computed(() => animeLoading.value);
const error = computed(() => {
  if (fetchError.value) return fetchError.value.message || 'Failed to load anime details';
  if (animeResponse.value && !animeResponse.value.success) return 'Failed to load anime details';
  return '';
});
const similarAnime = computed(() => (similarResponse.value?.success ? similarResponse.value.data : []));
const similarAnimePageSize = 6;
const similarAnimePage = ref(1);
const similarAnimeTotalPages = computed(() => Math.ceil(similarAnime.value.length / similarAnimePageSize));
const displayedSimilarAnime = computed(() => {
  const start = (similarAnimePage.value - 1) * similarAnimePageSize;
  return similarAnime.value.slice(start, start + similarAnimePageSize);
});
const bannerExpanded = ref(false);
const graphVisualizationMounted = ref(false);
const selectedSimilarByView = ref<string | null>(null);
const heroDetailsExpandedOverride = ref(false);
const heroToneGraphOverride = ref(false);
const similarByWindowRef = ref<HTMLElement | null>(null);

// ── Search Mode ──
const searchMode = ref(false);

// Handle legacy tab URLs — redirect /anime/:id/search to search mode, others just load normally
const initTab = route.params.tab as string | undefined;
if (initTab === 'search') {
  searchMode.value = true;
}

const buildAnimePath = (isSearch: boolean) =>
  isSearch ? `/anime/${encodeURIComponent(animeId.value)}/search` : `/anime/${encodeURIComponent(animeId.value)}`;

// Sync search mode to URL
watch(searchMode, isSearch => {
  const currentTab = route.params.tab as string | undefined;
  const targetTab = isSearch ? 'search' : undefined;
  const nextQuery = { ...route.query };
  if (!isSearch) {
    delete nextQuery.studios;
    delete nextQuery.genres;
    delete nextQuery.tags;
    delete nextQuery.searchPage;
  }
  const hadSearchQuery =
    route.query.studios !== undefined ||
    route.query.genres !== undefined ||
    route.query.tags !== undefined ||
    route.query.searchPage !== undefined;

  if (targetTab !== currentTab || (!isSearch && hadSearchQuery)) {
    router.replace({
      path: buildAnimePath(isSearch),
      query: nextQuery,
    });
  }
  if (!isSearch) {
    showStickyNav.value = false;
    window.scrollTo({ top: 0, behavior: 'smooth' });
  }
});

// Sync URL → search mode (back/forward)
watch(
  () => route.params.tab,
  tab => {
    searchMode.value = tab === 'search';
  },
);

// ── Sticky Jump Nav ──
const showStickyNav = ref(false);
const heroRef = ref<HTMLElement | null>(null);

const onScroll = () => {
  if (heroRef.value) {
    const rect = heroRef.value.getBoundingClientRect();
    showStickyNav.value = rect.top < -(rect.height * 0.3);
  }
};

onMounted(() => {
  window.addEventListener('scroll', onScroll, { passive: true });
});
onBeforeUnmount(() => {
  window.removeEventListener('scroll', onScroll);
});

const delay = (ms: number) => new Promise(resolve => window.setTimeout(resolve, ms));

const waitForRenderSettle = async (cycles = 4, intervalMs = 100) => {
  for (let i = 0; i < cycles; i += 1) {
    await nextTick();
    await delay(intervalMs);
  }
};

// Re-anchor a scrolled-to element while content above it settles, but back off
// instantly on any user scroll input so we never fight the user.
let scrollAbortController: AbortController | null = null;

const scrollToElement = (el: Element, _retries = 0, behavior: 'auto' | 'smooth' = 'smooth') => {
  scrollAbortController?.abort();
  const controller = new AbortController();
  scrollAbortController = controller;
  const { signal } = controller;

  const cancel = () => controller.abort();
  const passiveOpts: AddEventListenerOptions = { signal, passive: true };
  window.addEventListener('wheel', cancel, passiveOpts);
  window.addEventListener('touchstart', cancel, passiveOpts);
  window.addEventListener('mousedown', cancel, passiveOpts);
  window.addEventListener(
    'keydown',
    (e: KeyboardEvent) => {
      if (['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' ', 'Spacebar'].includes(e.key)) cancel();
    },
    { signal },
  );

  el.scrollIntoView({ behavior, block: 'start' });

  // While layout above shifts (e.g. graph mounting), keep the target pinned —
  // but jump without animation so it's not visually jarring, and only until
  // the user takes over or the budget runs out.
  const reanchor = () => {
    if (signal.aborted) return;
    const rect = el.getBoundingClientRect();
    const margin = parseFloat(getComputedStyle(el).scrollMarginTop) || 0;
    if (Math.abs(rect.top - margin) > 4) {
      el.scrollIntoView({ behavior: 'auto', block: 'start' });
    }
  };
  const ro = new ResizeObserver(reanchor);
  ro.observe(document.body);

  const stopTimer = window.setTimeout(cancel, 1500);
  signal.addEventListener('abort', () => {
    window.clearTimeout(stopTimer);
    ro.disconnect();
  });
};

const scrollToSection = (id: string) => {
  const el = document.getElementById(id);
  if (el) scrollToElement(el);
};

const shouldScrollToSimilarByWindow = (el: HTMLElement) => {
  const rect = el.getBoundingClientRect();
  const style = getComputedStyle(el);
  const margin = parseFloat(style.scrollMarginTop) || 0;
  const viewportHeight = window.innerHeight || document.documentElement.clientHeight || 0;

  // Leave the page in place when the section header is already visible below the sticky header.
  if (rect.top >= margin - 8 && rect.top <= viewportHeight) return false;

  // Nudge only when the section starts below the viewport or is tucked under the sticky header.
  return rect.top > viewportHeight || rect.top < margin - 8;
};

const openSearchMode = () => {
  searchMode.value = true;
};

const openSimilarByView = async (id: string) => {
  if (id === 'attributes') {
    openSearchMode();
    return;
  }
  selectedSimilarByView.value = id;
  await waitForRenderSettle();
  if (similarByWindowRef.value && shouldScrollToSimilarByWindow(similarByWindowRef.value)) {
    scrollToElement(similarByWindowRef.value, 0, 'auto');
  }
};

const applyHashState = (hash: string) => {
  heroDetailsExpandedOverride.value = false;
  heroToneGraphOverride.value = false;

  if (hash === '#descriptive-profile') {
    heroDetailsExpandedOverride.value = true;
    heroToneGraphOverride.value = true;
    return;
  }

  if (hash === '#graph') {
    if (graphSectionVisible.value) selectedSimilarByView.value = 'graph';
    return;
  }

  if (hash === '#similar-ops') {
    if (opCount.value > 0) selectedSimilarByView.value = 'similar-ops';
    return;
  }

  if (hash === '#studio-context') {
    if (studioContextVisible.value) selectedSimilarByView.value = 'studio-context';
    return;
  }

  if (hash === '#similar-anime') {
    if (similarAnime.value.length > 0) selectedSimilarByView.value = 'similar-anime';
  }
};

// ── Graph data ──
const initialGraphData = computed(() => (graphResponse.value?.success ? graphResponse.value.data : null));
const graphSectionVisible = computed(
  () =>
    !!anime.value && (!!initialGraphData.value || (anime.value.staff?.length || 0) > 0 || relations.value.length > 0),
);

// ── Favorite state ──
const isFavorited = computed(() => (anime.value ? checkIsFavorited(anime.value.anilistId) : false));

// ── Relations ──
const relations = computed(() => (relationsResponse.value?.success ? relationsResponse.value.data : []));

// ── Similar OPs ──
const allSimilarOps = computed(() =>
  similarOpsResponse.value?.success ? similarOpsResponse.value.data.items || [] : [],
);
const similarOpsPageSize = 12;
const similarOpsPage = ref(1);
const similarOps = computed(() => {
  const start = (similarOpsPage.value - 1) * similarOpsPageSize;
  return allSimilarOps.value.slice(start, start + similarOpsPageSize);
});
const similarOpsTotalPages = computed(() => Math.ceil(allSimilarOps.value.length / similarOpsPageSize));
const opCount = computed(() => anime.value?.opCount || 0);
const availableOps = computed(() => Array.from({ length: opCount.value }, (_, idx) => idx + 1));
const selectedOp = ref(1);
const selectedAnimeOpTitle = computed(() =>
  similarOpsResponse.value?.success ? similarOpsResponse.value.data.titleOp || null : null,
);

// Reset state when anime changes
watch(
  () => anime.value?.anilistId,
  () => {
    selectedOp.value = availableOps.value[0] ?? 1;
    similarAnimePage.value = 1;
    similarOpsResponse.value = null;
    similarOpsCache.value = {};
  },
);
watch(selectedOp, page => {
  if (page < 1 || page > opCount.value) return;
  similarOpsPage.value = 1;
  if (similarOpsCache.value[page]) {
    similarOpsResponse.value = similarOpsCache.value[page];
    return;
  }
  fetchSimilarOpsData(page);
});

// ── Studio context visibility (for sticky nav) ──
const studioContextVisible = computed(() => {
  // Check if anime has studio stats data
  return !!(anime.value?.averageScore && (anime.value?.studios?.length || 0) > 0);
});

const similarByOptions = computed(() => {
  const options: Array<{ id: string; label: string }> = [];
  if (graphSectionVisible.value) options.push({ id: 'graph', label: 'Staff' });
  if (opCount.value > 0) options.push({ id: 'similar-ops', label: 'Opening video' });
  if (similarAnime.value.length > 0) options.push({ id: 'similar-anime', label: 'Review description' });
  options.push({ id: 'attributes', label: 'Attributes' });
  return options;
});

const activeSimilarByLabel = computed(() => {
  if (selectedSimilarByView.value === 'studio-context') return 'Studio';
  return similarByOptions.value.find(option => option.id === selectedSimilarByView.value)?.label || 'Similar';
});

const namedStudios = computed<NamedItem[]>(() =>
  (anime.value?.studios || []).filter((studio): studio is NamedItem => typeof studio !== 'string' && !!studio.name),
);

// ── Adult content filtering for genres ──
const filteredGenres = computed(() => {
  return filterAdultGenres(anime.value?.genres, includeAdult.value);
});

const displayTitle = computed(() => {
  if (!anime.value) return '';
  return anime.value.titleEnglish || anime.value.title || anime.value.titleRomaji || 'Unknown Anime';
});

const topTags = computed(() => {
  if (!anime.value?.tags) return [];
  const filtered = anime.value.tags.filter((tag: RankedTag) => tag && tag.name);
  return filtered.sort((a: RankedTag, b: RankedTag) => (b.rank || 0) - (a.rank || 0) || a.name.localeCompare(b.name));
});

const RELATION_ORDER: Record<string, number> = {
  PREQUEL: 1,
  SEQUEL: 2,
  PARENT: 3,
  SIDE_STORY: 4,
  SPIN_OFF: 5,
  ALTERNATIVE: 6,
  SUMMARY: 7,
  COMPILATION: 8,
  ADAPTATION: 9,
  CHARACTER: 10,
  OTHER: 11,
};

const relatedWatchPath = computed(() =>
  relations.value
    .slice()
    .sort((a, b) => {
      const orderDiff =
        (RELATION_ORDER[a.relationType || 'OTHER'] || 99) - (RELATION_ORDER[b.relationType || 'OTHER'] || 99);
      if (orderDiff !== 0) return orderDiff;
      return (a.title_english || a.title || a.title_romaji || '').localeCompare(
        b.title_english || b.title || b.title_romaji || '',
      );
    })
    .slice(0, 6),
);

const relationCardAnime = (relation: AnimeRelation) => ({
  anilistId: relation.anilistId,
  title: relation.title_english || relation.title || relation.title_romaji || 'Unknown',
  coverImage_extraLarge: relation.coverImage_extraLarge,
  coverImage_large: relation.coverImage_large,
  coverImage: relation.coverImage,
  averageScore: relation.averageScore,
  format: relation.format,
  seasonYear: relation.seasonYear,
  description: relation.description,
});

const formatRelationType = (type: string) => {
  if (!type) return 'RELATED';
  return type.replace(/_/g, ' ');
};

// ── Search composable ──
const {
  searchFilters,
  excludeRelatedWorks,
  searchResults,
  searchLoading,
  searchTotal,
  searchPage,
  searchTotalPages,
  searchFilterCounts,
  loadingSearchCounts,
  showAllSearchTags,
  displayedSearchTags,
  hasSearchFilters,
  addSearchFilter,
  removeSearchFilter,
  clearSearchFilters,
  performTabSearch,
} = useAnimeSearch(anime, animeId, relations, topTags);

const addToSearch = (type: 'studio' | 'genre' | 'tag', value: string) => {
  searchMode.value = true;
  addSearchFilter(type, value);
};

useKeyboardShortcuts({
  Escape: () => {
    if (bannerExpanded.value) bannerExpanded.value = false;
    else if (searchMode.value) searchMode.value = false;
  },
});

// ── Favorite functions ──
const toggleFavorite = async () => {
  if (!anime.value) return;

  if (!isAuthenticated.value) {
    requireLogin({ type: 'favorite', animeId: anime.value.anilistId });
    return;
  }

  await toggleFavoriteCache(anime.value.anilistId);
};

// When anime data arrives or auth state changes, handle pending favorites
const handlePendingFavorite = async () => {
  const currentAnime = anime.value;
  if (!currentAnime || !isAuthenticated.value) return;

  await fetchFavorites();
  const pending = retrievePendingAction();
  if (pending?.type === 'favorite' && String(pending.animeId) === String(currentAnime.anilistId)) {
    clearPendingAction();
    if (!checkIsFavorited(currentAnime.anilistId)) {
      const success = await addFavorite(currentAnime.anilistId);
      if (success) {
        snackbar.showSuccess('Added to favorites!');
      }
    }
  }
};

watch(anime, () => handlePendingFavorite(), { immediate: true });
watch(isAuthenticated, authed => {
  if (authed) handlePendingFavorite();
});

// ── Set page title ──
watchEffect(() => {
  document.title = (anime.value ? displayTitle.value : 'Loading...') + ' - Anigraph';
});

// ── Scroll to hash target once upstream content has loaded ──
// Maps each section to the fetches that render content *above* it.
// We wait for those fetches to resolve so the layout is stable before scrolling.
const sectionDeps: Record<string, () => Promise<unknown[]>> = {
  '#hero': () => Promise.all([animePromise]),
  '#description': () => Promise.all([animePromise]),
  '#graph': () => Promise.all([animePromise, graphPromise]),
  '#descriptive-profile': () => Promise.all([animePromise]),
  '#similar-ops': () => Promise.all([animePromise, graphPromise]),
  '#studio-context': () => Promise.all([animePromise, graphPromise]),
  '#similar-anime': () => Promise.all([animePromise, graphPromise, _similarPromise]),
};

const hashTargetMap: Record<string, string> = {
  '#graph': '#similar-by-window',
  '#similar-ops': '#similar-by-window',
  '#studio-context': '#similar-by-window',
  '#similar-anime': '#similar-by-window',
};

const scrollToHash = async () => {
  const hash = route.hash;
  if (!hash) return;

  // Wait for all data that affects layout above the target
  const waitFor = sectionDeps[hash];
  if (waitFor) await waitFor();

  applyHashState(hash);

  // Give async sections time to render and expand before scrolling
  await waitForRenderSettle();

  const targetSelector = hashTargetMap[hash] || hash;
  const el = document.querySelector(targetSelector) as HTMLElement | null;
  if (el) {
    scrollToElement(el);
    el.classList.remove('hash-arrival-pulse');
    void el.offsetWidth; // restart the animation if the class was already applied
    el.classList.add('hash-arrival-pulse');
    window.setTimeout(() => el.classList.remove('hash-arrival-pulse'), 2600);
  }
};

// ── Fetch data on mount and when animeId changes ──
let animePromise: Promise<void>;
let graphPromise: Promise<void>;
let _relationsPromise: Promise<void>;
let _similarPromise: Promise<void>;

const startFetches = () => {
  animePromise = fetchAnimeData();
  graphPromise = fetchGraphData();
  _relationsPromise = fetchRelationsData();
  _similarPromise = fetchSimilarData();

  if (route.hash) scrollToHash();
};

onMounted(startFetches);

watch(
  selectedSimilarByView,
  currentView => {
    if (currentView !== 'similar-ops' || opCount.value < 1) return;
    const queryOp = Number(route.query.op);
    const initialOp = Number.isInteger(queryOp) && queryOp >= 1 && queryOp <= opCount.value ? queryOp : 1;
    if (similarOpsCache.value[initialOp]) {
      similarOpsResponse.value = similarOpsCache.value[initialOp];
      selectedOp.value = initialOp;
      return;
    }
    selectedOp.value = initialOp;
    fetchSimilarOpsData(initialOp);
  },
  { immediate: true },
);

watch(
  () => route.hash,
  hash => {
    if (hash) {
      scrollToHash();
      return;
    }

    heroDetailsExpandedOverride.value = false;
    heroToneGraphOverride.value = false;
  },
);

watch(animeId, () => {
  graphVisualizationMounted.value = false;
  selectedSimilarByView.value = null;
  searchMode.value = false;
  showStickyNav.value = false;
  graphResponse.value = null;
  relationsResponse.value = null;
  relationsLoading.value = true;
  similarResponse.value = null;
  similarOpsResponse.value = null;
  similarOpsCache.value = {};

  startFetches();
});
</script>

<style>
/* Unscoped: applied to hash-targeted elements, some of which live in child components */
.hash-arrival-pulse {
  animation: hash-arrival-pulse 2.6s ease-out;
  border-radius: 12px;
}

@keyframes hash-arrival-pulse {
  0%,
  45% {
    background: rgba(var(--v-theme-warning), 0.14);
    box-shadow: inset 0 0 0 1.5px rgba(var(--v-theme-warning), 0.55);
  }
  100% {
    background: transparent;
    box-shadow: inset 0 0 0 1.5px transparent;
  }
}
</style>

<style scoped>
.anime-card-placeholder {
  aspect-ratio: 0.7;
  width: 100%;
}

.anime-detail-container {
  max-width: 1280px;
  margin: 0 auto;
  padding-top: 16px;
}

/* Keep prose sections at a comfortable reading width */
#hero {
  max-width: 1100px;
  margin-left: auto;
  margin-right: auto;
}

#description {
  max-width: 1100px;
  width: 100%;
  margin-left: auto;
  margin-right: auto;
}

/* Scroll sections */
.scroll-sections {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.franchise-path-card {
  padding: 18px 20px 16px;
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.98), rgba(253, 251, 247, 0.98));
  border: 1px solid rgba(99, 70, 43, 0.14);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-xs);
  position: relative;
}

.franchise-path-card::before {
  content: '';
  position: absolute;
  inset: 0 0 auto 0;
  height: 4px;
  border-radius: var(--radius-lg) var(--radius-lg) 0 0;
  background: var(--gradient-accent-bar);
}

.similar-by-window {
  padding: 18px 22px 22px;
  background: linear-gradient(180deg, rgba(248, 244, 238, 0.94), rgba(246, 241, 234, 0.9));
  border: 1px solid rgba(99, 70, 43, 0.11);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-xs);
}

.similar-by-window__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 14px;
}

.similar-by-window__close {
  color: rgba(84, 62, 42, 0.7);
}

.similar-by-window__body {
  min-width: 0;
}

.section-header-row {
  display: flex;
  gap: 16px;
  align-items: flex-start;
  justify-content: space-between;
}

.section-kicker {
  color: rgba(74, 53, 34, 0.68);
  font-size: 0.72rem;
  font-weight: 700;
  letter-spacing: 0.12em;
  text-transform: uppercase;
}

.related-works-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
  margin-top: 16px;
}

.related-work-item {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}

.relation-meta {
  display: flex;
  justify-content: flex-start;
  padding-left: 4px;
}

.relation-pill {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 22px;
  padding: 0 9px;
  border-radius: 999px;
  background: rgba(167, 139, 105, 0.12);
  border: 1px solid rgba(167, 139, 105, 0.2);
  color: rgba(84, 62, 42, 0.72);
  font-size: 0.6rem;
  font-weight: 700;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}

.v-theme--dark .franchise-path-card {
  background: linear-gradient(180deg, rgba(var(--color-surface-rgb), 0.98), rgba(var(--color-bg-rgb), 0.98));
  border-color: var(--color-primary-border);
}

.v-theme--dark .similar-by-window {
  background: linear-gradient(180deg, rgba(var(--color-surface-rgb), 0.94), rgba(var(--color-bg-rgb), 0.9));
  border-color: var(--color-primary-border);
}

.v-theme--dark .similar-by-window__close {
  color: var(--color-text-muted);
}

.v-theme--dark .section-kicker {
  color: var(--color-text-muted);
}

.v-theme--dark .relation-pill {
  background: var(--color-primary-muted);
  border-color: var(--color-primary-border);
  color: var(--color-text-muted);
}

/* 64px AppBar + 48px sticky jump nav + 16px breathing room */
.scroll-section,
[id='hero'],
[id='description'],
[id='similar-by-window'],
[id='similar-anime'],
[id='similar-ops'],
[id='studio-context'],
[id='promo-art'] {
  scroll-margin-top: 128px;
}

:deep([id='descriptive-profile']) {
  scroll-margin-top: 128px;
}

.advanced-section-header {
  margin-bottom: 16px;
}

/* Graph */
.graph-visualization-wrapper.graph-loading {
  min-height: 700px;
}

/* Horizontal scroll rows */
.horizontal-scroll-row {
  display: flex;
  gap: 16px;
  overflow-x: auto;
  padding: 4px 0 12px;
  scrollbar-width: thin;
}

.scroll-card-item {
  flex: 0 0 150px;
  max-width: 150px;
}

.scroll-card-item :deep(.v-img) {
  max-height: 220px;
}

@media (min-width: 600px) {
  .related-works-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .scroll-card-item {
    flex: 0 0 170px;
    max-width: 170px;
  }

  .scroll-card-item :deep(.v-img) {
    max-height: 250px;
  }
}

@media (min-width: 960px) {
  .related-works-grid {
    grid-template-columns: repeat(5, minmax(0, 1fr));
  }
}

@media (max-width: 900px) {
  .similar-by-window,
  .franchise-path-card {
    padding: 18px;
  }

  .similar-by-window__header,
  .section-header-row {
    flex-direction: column;
  }
}

/* Similar OPs */
.similar-op-col {
  padding-bottom: 28px !important;
}
.similar-ops-grid-shell {
  position: relative;
  min-height: 280px;
}
.similar-ops-loading-overlay {
  position: absolute;
  inset: 0;
  pointer-events: none;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(var(--v-theme-surface), 0.72);
  backdrop-filter: blur(2px);
  border-radius: 16px;
}
.similar-op-skeleton-card {
  height: 260px;
  border-radius: 18px;
  background: linear-gradient(
    90deg,
    rgba(var(--v-theme-surface-variant), 0.7) 0%,
    rgba(var(--v-theme-surface-variant), 0.95) 50%,
    rgba(var(--v-theme-surface-variant), 0.7) 100%
  );
  background-size: 200% 100%;
  animation: sakuga-skeleton-shimmer 1.6s ease-in-out infinite;
}
.similar-op-footer {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 4px 8px;
  font-size: 0.75rem;
}
.similar-op-link {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  color: rgb(var(--v-theme-primary));
  font-weight: 500;
  text-decoration: none;
  position: relative;
  z-index: 1;
  cursor: pointer;
  pointer-events: auto;
  line-height: 1;
}
.similar-op-link:hover {
  text-decoration: underline;
}

#similar-ops :deep(.v-expansion-panel-title) {
  overflow: visible;
}
.similar-op-toggle-wrap {
  max-width: 100%;
  overflow-x: auto;
  overflow-y: hidden;
  scrollbar-width: thin;
}

.similar-op-toggle {
  display: inline-flex;
  flex-wrap: nowrap;
}

.similar-op-toggle-wrap :deep(.v-btn-toggle) {
  display: inline-flex;
  flex-wrap: nowrap;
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

/* Search Mode */
.search-mode-header {
  display: flex;
  align-items: center;
  padding: 8px 0;
  border-bottom: 1px solid rgba(var(--v-border-color), var(--v-border-opacity, 0.12));
}

.cursor-pointer {
  cursor: pointer;
}

.gap-2 {
  gap: 8px;
}

/* Banner */
.banner-container {
  position: relative;
  cursor: pointer;
  overflow: hidden;
}

.banner-overlay {
  position: fixed;
  inset: 0;
  z-index: 10000;
  background: rgba(var(--color-overlay-rgb), 0.9);
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: default;
  padding: env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left);
}

.banner-overlay-close {
  position: absolute;
  top: calc(16px + env(safe-area-inset-top));
  right: calc(16px + env(safe-area-inset-right));
  z-index: 10001;
  background: rgba(var(--color-overlay-rgb), 0.5) !important;
  transition:
    background 0.2s ease,
    box-shadow 0.2s ease;
  cursor: pointer;
}

.banner-overlay-close:hover {
  background: rgba(var(--color-text-rgb), 0.15) !important;
  box-shadow: 0 0 0 4px rgba(var(--color-text-rgb), 0.1);
}

.banner-overlay-img {
  max-width: 90vw;
  max-height: 90vh;
  object-fit: contain;
  border-radius: 4px;
  user-select: none;
  -webkit-user-drag: none;
  cursor: pointer;
}

.banner-fade-enter-active,
.banner-fade-leave-active {
  transition: opacity 0.3s ease;
}

.banner-fade-enter-from,
.banner-fade-leave-to {
  opacity: 0;
}

.v-main {
  overflow-x: visible;
}
</style>
