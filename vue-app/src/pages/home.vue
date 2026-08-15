<template>
  <v-app>
    <AppBar clickable-title @title-click="handleClearSearch" />

    <v-main class="masonry-page">
      <!-- Toolbar: Title + Filters + Card Size -->
      <v-container fluid class="toolbar-section">
        <ViewToolbar v-model:card-size="cardSize" :show-sort="false" :show-year-markers="false">
          <template #left>
            <div class="d-flex align-center flex-nowrap filters-row" style="gap: 12px; overflow-x: auto">
              <div class="page-title-section">
                <v-menu>
                  <template #activator="{ props: menuProps }">
                    <div class="d-flex align-center title-dropdown" v-bind="menuProps">
                      <v-icon color="primary" size="28" class="mr-2">mdi-view-grid</v-icon>
                      <h1 class="text-h5 font-weight-bold mb-0 page-title-gradient">{{ pageTitle }}</h1>
                      <v-icon size="20" class="ml-1" color="primary">mdi-chevron-down</v-icon>
                    </div>
                  </template>
                  <v-list density="compact">
                    <v-list-item
                      v-for="opt in typeFormatOptions"
                      :key="opt.value"
                      :active="selectedTypeFormat === opt.value"
                      @click="
                        selectedTypeFormat = opt.value;
                        onTypeFormatChange();
                      "
                    >
                      <v-list-item-title>{{ opt.title }}</v-list-item-title>
                    </v-list-item>
                  </v-list>
                </v-menu>
                <p class="text-caption text-medium-emphasis ml-9 mb-0">Discover anime and manga</p>
              </div>

              <!-- Desktop inline primary filters (hidden on mobile, where they move into the sheet) -->
              <template v-if="!mobile">
                <v-divider vertical class="mx-2" style="height: 40px" />

                <!-- Era Filter -->
                <v-select
                  v-model="selectedEra"
                  :items="eraOptions"
                  label="Era"
                  clearable
                  variant="outlined"
                  density="compact"
                  hide-details
                  style="min-width: 145px; flex-shrink: 0"
                  @update:model-value="onFilterChange"
                />

                <!-- Custom Year Range (shown when Custom Range is selected) -->
                <template v-if="selectedEra === 'custom'">
                  <v-text-field
                    v-model.number="customYearMin"
                    label="Year From"
                    type="number"
                    variant="outlined"
                    density="compact"
                    hide-details
                    :min="1940"
                    :max="2030"
                    style="min-width: 110px; flex-shrink: 0"
                    @update:model-value="onFilterChange"
                  />
                  <v-text-field
                    v-model.number="customYearMax"
                    label="Year To"
                    type="number"
                    variant="outlined"
                    density="compact"
                    hide-details
                    :min="1940"
                    :max="2030"
                    style="min-width: 110px; flex-shrink: 0"
                    @update:model-value="onFilterChange"
                  />
                </template>

                <!-- Genres (include) -->
                <v-autocomplete
                  v-model="selectedGenres"
                  :items="includeGenreItems"
                  :loading="loadingFilters"
                  label="Genres"
                  autocomplete="off"
                  variant="outlined"
                  density="compact"
                  multiple
                  chips
                  closable-chips
                  clearable
                  hide-details
                  style="min-width: 200px; flex-shrink: 0"
                  @update:model-value="onFilterChange"
                >
                  <template #chip="{ props: chipProps, item }">
                    <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
                  </template>
                </v-autocomplete>

                <!-- Tags (include) -->
                <v-autocomplete
                  v-model="selectedTags"
                  :items="includeTagItems"
                  :loading="loadingFilters"
                  label="Tags"
                  autocomplete="off"
                  variant="outlined"
                  density="compact"
                  multiple
                  chips
                  closable-chips
                  clearable
                  hide-details
                  style="min-width: 200px; flex-shrink: 0"
                  @update:model-value="onFilterChange"
                >
                  <template #chip="{ props: chipProps, item }">
                    <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
                  </template>
                </v-autocomplete>

                <!-- Sort By -->
                <div class="d-flex align-center" style="gap: 4px">
                  <v-select
                    v-model="currentSort"
                    :items="displaySortOptions"
                    label="Sort by"
                    variant="outlined"
                    density="compact"
                    hide-details
                    style="min-width: 130px; flex-shrink: 0"
                    @update:model-value="onFilterChange"
                  />
                  <v-btn
                    v-if="currentSort !== 'random'"
                    icon
                    color="primary"
                    variant="tonal"
                    density="compact"
                    :title="sortOrder === 'desc' ? 'Descending' : 'Ascending'"
                    @click="toggleSortOrder"
                  >
                    <v-icon>{{ sortOrder === 'desc' ? 'mdi-arrow-down' : 'mdi-arrow-up' }}</v-icon>
                  </v-btn>
                </div>
              </template>

              <!-- Filters: dropdown menu on desktop (excludes + advanced), button on mobile (opens sheet) -->
              <v-menu
                v-if="!mobile"
                v-model="filtersOpen"
                :close-on-content-click="false"
                location="bottom end"
                offset="8"
              >
                <template #activator="{ props: menuProps }">
                  <v-btn v-bind="menuProps" variant="outlined" color="primary" density="compact" class="flex-shrink-0">
                    <v-icon start>mdi-tune-variant</v-icon>
                    Filters<template v-if="panelFilterCount"> ({{ panelFilterCount }})</template>
                  </v-btn>
                </template>
                <v-card width="400" max-width="92vw" class="filter-menu-card">
                  <v-card-text>
                    <FilterPanel
                      v-model:exclude-genres="excludedGenres"
                      v-model:exclude-tags="excludedTags"
                      v-model:season="selectedSeason"
                      v-model:score="scoreRange"
                      v-model:episodes-min="episodesMin"
                      v-model:episodes-max="episodesMax"
                      :available-genres="availableGenres"
                      :available-tags="availableTags"
                      :loading-filters="loadingFilters"
                      @change="onFilterChange"
                    />
                  </v-card-text>
                </v-card>
              </v-menu>
              <v-btn
                v-else
                variant="outlined"
                color="primary"
                density="compact"
                class="flex-shrink-0"
                @click="filtersOpen = true"
              >
                <v-icon start>mdi-tune-variant</v-icon>
                Filters<template v-if="totalFilterCount"> ({{ totalFilterCount }})</template>
              </v-btn>

              <!-- Clear Filters Button (desktop convenience) -->
              <v-btn
                v-if="!mobile && hasActiveFilters"
                variant="text"
                color="error"
                density="compact"
                class="flex-shrink-0"
                @click="clearAllFilters"
              >
                <v-icon start>mdi-filter-remove</v-icon>
                Clear All
              </v-btn>
            </div>
          </template>
        </ViewToolbar>

        <!-- Mobile filter dialog (fullscreen, full filter set) -->
        <v-dialog v-if="mobile" v-model="filtersOpen" fullscreen :scrim="false" transition="dialog-bottom-transition">
          <v-card class="mobile-filter-card">
            <v-toolbar density="comfortable" color="surface">
              <v-btn icon="mdi-close" @click="filtersOpen = false" />
              <span class="text-h6">Filters</span>
              <v-spacer />
              <v-btn v-if="hasActiveFilters" variant="text" color="error" @click="clearAllFilters">Clear</v-btn>
            </v-toolbar>
            <v-card-text class="filter-sheet-body">
              <FilterPanel
                v-model:era="selectedEra"
                v-model:year-min="customYearMin"
                v-model:year-max="customYearMax"
                v-model:genres="selectedGenres"
                v-model:tags="selectedTags"
                v-model:exclude-genres="excludedGenres"
                v-model:exclude-tags="excludedTags"
                v-model:season="selectedSeason"
                v-model:score="scoreRange"
                v-model:episodes-min="episodesMin"
                v-model:episodes-max="episodesMax"
                v-model:sort="currentSort"
                v-model:order="sortOrder"
                full
                show-sort
                :available-genres="availableGenres"
                :available-tags="availableTags"
                :loading-filters="loadingFilters"
                :sort-options="displaySortOptions"
                @change="onFilterChange"
              />
            </v-card-text>
            <v-divider />
            <div class="pa-3">
              <v-btn block color="primary" size="large" @click="filtersOpen = false">Show results</v-btn>
            </div>
          </v-card>
        </v-dialog>

        <!-- Active filters summary (chips for every active dimension, individually removable) -->
        <ActiveFilters
          :has-filters="hasActiveFilters"
          :summary="activeFilterSummary"
          class="mt-2"
          @clear-all="clearAllFilters"
        >
          <v-chip v-if="selectedEra" size="small" closable class="mr-1 mb-1" @click:close="removeFilter('era')">
            {{ eraLabel(selectedEra) }}
          </v-chip>
          <v-chip
            v-for="g in selectedGenres"
            :key="`g-${g}`"
            size="small"
            color="primary"
            variant="tonal"
            closable
            class="mr-1 mb-1"
            @click:close="removeGenre(g)"
          >
            {{ g }}
          </v-chip>
          <v-chip
            v-for="t in selectedTags"
            :key="`t-${t}`"
            size="small"
            color="primary"
            variant="tonal"
            closable
            class="mr-1 mb-1"
            @click:close="removeTag(t)"
          >
            {{ t }}
          </v-chip>
          <v-chip
            v-for="g in excludedGenres"
            :key="`xg-${g}`"
            size="small"
            color="error"
            variant="tonal"
            closable
            class="mr-1 mb-1"
            @click:close="removeExcludeGenre(g)"
          >
            <v-icon start size="x-small">mdi-cancel</v-icon>
            {{ g }}
          </v-chip>
          <v-chip
            v-for="t in excludedTags"
            :key="`xt-${t}`"
            size="small"
            color="error"
            variant="tonal"
            closable
            class="mr-1 mb-1"
            @click:close="removeExcludeTag(t)"
          >
            <v-icon start size="x-small">mdi-cancel</v-icon>
            {{ t }}
          </v-chip>
          <v-chip v-if="selectedSeason" size="small" closable class="mr-1 mb-1" @click:close="removeFilter('season')">
            {{ seasonLabel(selectedSeason) }}
          </v-chip>
          <v-chip v-if="scoreChanged" size="small" closable class="mr-1 mb-1" @click:close="removeFilter('score')">
            Score {{ scoreRange[0] }}–{{ scoreRange[1] }}
          </v-chip>
          <v-chip
            v-if="episodesMin || episodesMax"
            size="small"
            closable
            class="mr-1 mb-1"
            @click:close="removeFilter('episodes')"
          >
            Eps {{ episodesMin || 0 }}–{{ episodesMax || '∞' }}
          </v-chip>
        </ActiveFilters>
      </v-container>

      <!-- No Results State -->
      <v-container v-if="!initialLoading && animeList.length === 0" class="empty-state-inline">
        <v-icon size="64" color="grey">mdi-animation-outline</v-icon>
        <p class="text-h6 mt-4">No anime found</p>
        <p class="text-body-1 text-medium-emphasis">Try different filters or search query</p>
      </v-container>

      <!-- Loading State (only when there's nothing to show yet) -->
      <v-container v-if="initialLoading && animeList.length === 0" class="loading-container">
        <v-progress-circular indeterminate color="primary" size="64" />
        <p class="text-h6 mt-4">Loading anime...</p>
      </v-container>

      <!-- Anime Grid: stays mounted through filter/search refreshes (dimmed with
           an overlay spinner) — unmounting hundreds of cards to show a full-page
           spinner and remounting them after was the costliest render in the app. -->
      <v-container
        v-if="animeList.length > 0"
        fluid
        class="grid-section"
        :class="{ 'grid-section--refreshing': initialLoading }"
      >
        <div v-if="initialLoading" class="grid-refresh-overlay">
          <v-progress-circular indeterminate color="primary" size="48" />
        </div>
        <DynamicScroller :items="animeRows" :min-item-size="200" key-field="id" page-mode>
          <template #default="{ item: row, index, active }">
            <DynamicScrollerItem :item="row" :active="active" :data-index="index">
              <v-row>
                <v-col
                  v-for="(anime, colIdx) in row.items"
                  :key="anime.id || anime.anilistId || `${row.id}-${colIdx}`"
                  cols="12"
                  sm="6"
                  md="4"
                  :lg="cardColSize"
                >
                  <AnimeCard :anime="anime" />
                </v-col>
              </v-row>
            </DynamicScrollerItem>
          </template>
        </DynamicScroller>
      </v-container>

      <!-- Search Pagination -->
      <v-container v-if="isSearchMode && searchTotalPages > 1 && !initialLoading" class="d-flex justify-center py-6">
        <v-pagination
          :model-value="searchPage"
          :length="searchTotalPages"
          :total-visible="7"
          rounded
          @update:model-value="onSearchPageChange"
        />
      </v-container>

      <!-- Loading More Indicator / Infinite Scroll Sentinel -->
      <div ref="sentinel" class="loading-more">
        <v-progress-circular v-if="loadingMore" indeterminate color="primary" size="48" />
      </div>

      <!-- Floating Search Bar -->
      <SearchBar
        floating
        show-arrow-button
        density="comfortable"
        hide-details
        label=""
        placeholder="Search works, staff, studios..."
        tracking-source="home"
        @search="handleSearch"
      />
    </v-main>

    <AppFooter />
  </v-app>
</template>

<script setup lang="ts">
import { ref, shallowRef, computed, watch, onMounted, onBeforeUnmount, nextTick } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { useDisplay } from 'vuetify';
import { useSettings } from '@/composables/useSettings';
import { useCardSize } from '@/composables/useCardSize';
import { useVirtualGrid } from '@/composables/useVirtualGrid';
import { useAnimeFilters } from '@/composables/useAnimeFilters';
import { useAuth } from '@/composables/useAuth';
import { usePersonalization } from '@/composables/usePersonalization';
import { api, type ApiResponse, type ApiResultsResponse } from '@/utils/api';
import { FORMAT_LABELS_PLURAL } from '@/utils/formatters';
import type { AnimeSummary } from '@/types/entities';
import type { GenresTagsResponse } from '@/types/api';

interface SearchUnifiedResponse extends ApiResultsResponse<{ anime?: AnimeSummary[] }> {
  total?: { anime?: number };
}

interface UmamiTracker {
  track: (event: string, data?: Record<string, unknown>) => void;
}

const route = useRoute();
const router = useRouter();
const { mobile } = useDisplay();
const { includeAdult } = useSettings();

const animeList = shallowRef<AnimeSummary[]>([]);
const initialLoading = ref(true);
const loadingMore = ref(false);
const isSearchMode = ref(false);
const currentSearchQuery = ref('');
const sentinel = ref<HTMLElement | null>(null);
const currentOffset = ref(0);
const hasMoreResults = ref(true);
const searchPage = ref(1);
const searchTotal = ref(0);
const searchPerPage = 18;

const searchTotalPages = computed(() => Math.ceil(searchTotal.value / searchPerPage));

const getAnimeKey = (anime: AnimeSummary, fallbackIndex: number) =>
  anime.id ?? anime.anilistId ?? `${anime.title}-${fallbackIndex}`;

const mergeUniqueAnime = (existing: AnimeSummary[], incoming: AnimeSummary[]) => {
  if (incoming.length === 0) return existing;

  const seen = new Set(existing.map((anime, index) => getAnimeKey(anime, index)));
  const merged = [...existing];

  incoming.forEach((anime, index) => {
    const key = getAnimeKey(anime, index);
    if (seen.has(key)) return;
    seen.add(key);
    merged.push(anime);
  });

  return merged;
};

// Card size
const { cardSize, cardColSize } = useCardSize('small');

// Virtual grid rows for anime list
const { rows: animeRows } = useVirtualGrid(animeList, cardColSize);

// Shared filter state + param/URL building (sort, type, format, era, genres, tags,
// season, score, episodes). See useAnimeFilters.
const {
  selectedEra,
  customYearMin,
  customYearMax,
  selectedGenres,
  selectedTags,
  excludedGenres,
  excludedTags,
  selectedSeason,
  scoreRange,
  episodesMin,
  episodesMax,
  currentSort,
  sortOrder,
  currentType,
  currentFormat,
  buildPopularParams,
  buildSearchParams,
  toQuery,
  restoreFromQuery,
  hasActiveFilters,
  clearAll,
} = useAnimeFilters();

// Type/format dropdown options
const typeFormatOptions = [
  { title: 'Anime & Manga', value: '' },
  { title: 'All Anime', value: 'anime:' },
  ...['TV', 'MOVIE', 'OVA', 'ONA', 'SPECIAL', 'TV_SHORT', 'MUSIC'].map(f => ({
    title: FORMAT_LABELS_PLURAL[f],
    value: `anime:${f}`,
  })),
  { title: 'All Manga', value: 'manga:' },
  ...['MANGA', 'NOVEL', 'ONE_SHOT'].map(f => ({
    title: FORMAT_LABELS_PLURAL[f],
    value: `manga:${f}`,
  })),
];

// Computed v-model for the type/format dropdown
const selectedTypeFormat = computed({
  get() {
    if (!currentType.value && !currentFormat.value) return '';
    return `${currentType.value || ''}:${currentFormat.value || ''}`;
  },
  set(val: string) {
    if (!val) {
      currentType.value = null;
      currentFormat.value = null;
    } else {
      const [type, format] = val.split(':');
      currentType.value = type || null;
      currentFormat.value = format || null;
    }
  },
});

const onTypeFormatChange = () => {
  onFilterChange();
};

// Initialize includeAdult from URL query if present
if (route.query.includeAdult === 'true') {
  const { setIncludeAdult } = useSettings();
  setIncludeAdult(true);
}

// Genre/tag option data (the selected values live in useAnimeFilters)
const availableGenres = ref<string[]>([]);
const availableTags = ref<string[]>([]);
const loadingFilters = ref(false);

// Filters menu (desktop) / bottom sheet (mobile) open state
const filtersOpen = ref(false);

const seasonOptions = [
  { title: 'Winter', value: 'WINTER' },
  { title: 'Spring', value: 'SPRING' },
  { title: 'Summer', value: 'SUMMER' },
  { title: 'Fall', value: 'FALL' },
];

// Inline include lists drop anything currently excluded (include/exclude are mutually exclusive).
const includeGenreItems = computed(() => availableGenres.value.filter(g => !excludedGenres.value.includes(g)));
const includeTagItems = computed(() => availableTags.value.filter(t => !excludedTags.value.includes(t)));

const scoreChanged = computed(() => scoreRange.value[0] !== 0 || scoreRange.value[1] !== 100);

// Count of dimensions that live in the desktop Filters dropdown (excludes + advanced).
const panelFilterCount = computed(() => {
  let n = 0;
  if (excludedGenres.value.length > 0) n++;
  if (excludedTags.value.length > 0) n++;
  if (selectedSeason.value) n++;
  if (scoreChanged.value) n++;
  if (episodesMin.value || episodesMax.value) n++;
  return n;
});

// Count of all active dimensions (mobile button, where everything lives in the sheet).
const totalFilterCount = computed(() => {
  let n = panelFilterCount.value;
  if (selectedEra.value) n++;
  if (selectedGenres.value.length > 0) n++;
  if (selectedTags.value.length > 0) n++;
  return n;
});

const eraLabel = (value: string) => eraOptions.find(o => o.value === value)?.title || value;
const seasonLabel = (value: string) => seasonOptions.find(o => o.value === value)?.title || value;

const activeFilterSummary = computed(() => {
  const n = totalFilterCount.value;
  return n === 1 ? '1 filter active' : `${n} filters active`;
});

const removeGenre = (g: string) => {
  selectedGenres.value = selectedGenres.value.filter(x => x !== g);
  onFilterChange();
};
const removeTag = (t: string) => {
  selectedTags.value = selectedTags.value.filter(x => x !== t);
  onFilterChange();
};
const removeExcludeGenre = (g: string) => {
  excludedGenres.value = excludedGenres.value.filter(x => x !== g);
  onFilterChange();
};
const removeExcludeTag = (t: string) => {
  excludedTags.value = excludedTags.value.filter(x => x !== t);
  onFilterChange();
};
const removeFilter = (dim: 'era' | 'season' | 'score' | 'episodes') => {
  if (dim === 'era')
    selectedEra.value = null; // watch clears custom years too
  else if (dim === 'season') selectedSeason.value = null;
  else if (dim === 'score') scoreRange.value = [0, 100];
  else if (dim === 'episodes') {
    episodesMin.value = null;
    episodesMax.value = null;
  }
  onFilterChange();
};

const sortOptions = [
  { title: 'Random', value: 'random' },
  { title: 'Score', value: 'score' },
  { title: 'Year', value: 'year' },
  { title: 'Title', value: 'title' },
];

// "For You" interest-based sort is offered only to logged-in users; for eligible
// users it also becomes the default on the base browse page (see onMounted).
const { isAuthenticated, whenAuthResolved } = useAuth();
const { fetchEligibility } = usePersonalization();
const displaySortOptions = computed(() =>
  isAuthenticated.value ? [{ title: 'For You', value: 'for-you' }, ...sortOptions] : sortOptions,
);

const eraOptions = [
  { title: 'Pre-1960s', value: 'pre-1960' },
  { title: '1960s-1980s', value: '1960s-1980s' },
  { title: '1990s-2000s', value: '1990s-2000s' },
  { title: '2010s', value: '2010s' },
  { title: '2020s', value: '2020s' },
  { title: 'Custom Range', value: 'custom' },
];

// Computed page title based on sort, type, and search mode
const pageTitle = computed(() => {
  // Determine type label
  let typeLabel = 'Anime & Manga'; // Default to both on home page
  if (currentType.value === 'manga') {
    typeLabel = currentFormat.value ? '' : 'All Manga';
  } else if (currentType.value === 'anime') {
    typeLabel = currentFormat.value ? '' : 'All Anime';
  }

  // Get formatted label for the format
  const formatLabel = currentFormat.value ? FORMAT_LABELS_PLURAL[currentFormat.value] || currentFormat.value : '';

  // Build final title
  const contentLabel = formatLabel || typeLabel;

  let title = contentLabel;
  if (!isSearchMode.value) {
    switch (currentSort.value) {
      case 'top':
      case 'score':
        title = `Top Rated ${contentLabel}`;
        break;
      case 'new':
        title = `New ${contentLabel}`;
        break;
      case 'trending':
        title = `Trending ${contentLabel}`;
        break;
      case 'popular':
        title = `Popular ${contentLabel}`;
        break;
      case 'year':
        title = `Newest ${contentLabel}`;
        break;
      case 'title':
        title = `${contentLabel} A\u2013Z`;
        break;
    }
  }

  return title;
});

// Fetch available genres and tags
const fetchFilters = async () => {
  loadingFilters.value = true;
  try {
    const response = await api<GenresTagsResponse>('/anime/genres-tags', {
      params: { includeAdult: String(includeAdult.value) },
    });
    if (response.success) {
      availableGenres.value = response.genres || [];
      availableTags.value = response.tags || [];
    }
  } catch {
    // Silently fail - filters won't be available
  } finally {
    loadingFilters.value = false;
  }
};

const fetchRandomAnime = async (limit: number = 18, offset: number = 0) => {
  try {
    const params: Record<string, string | number | boolean | string[]> = {
      limit,
      offset,
      includeAdult: includeAdult.value,
      sort: currentSort.value,
      order: sortOrder.value,
    };

    // Quality gate: browse always requires rated entries with >2 staff. The gate
    // sticks across type/filter/sort changes — not just the pristine base view —
    // so touching a filter can't silently let unrated stub entries in.
    params.minStaff = 3;
    params.hasRating = true;
    if (currentType.value) {
      params.type = currentType.value;
    }

    // Layer the shared filter dimensions (format, era, genres, tags, season, score, episodes)
    Object.assign(params, buildPopularParams());

    const response = await api<ApiResponse<AnimeSummary[]>>('/anime/popular', { params });
    return response.success && response.data ? response.data : [];
  } catch {
    return [];
  }
};

const toggleSortOrder = () => {
  sortOrder.value = sortOrder.value === 'desc' ? 'asc' : 'desc';
  onFilterChange();
};

const clearAllFilters = async () => {
  clearAll();
  await onFilterChange();
};

const onFilterChange = async () => {
  // Track filter change event in Umami
  const umami =
    typeof window !== 'undefined' ? (window as typeof globalThis & { umami?: UmamiTracker }).umami : undefined;
  if (umami) {
    const filterData: Record<string, string | number> = {};
    if (selectedEra.value) filterData.era = selectedEra.value;
    if (customYearMin.value) filterData.yearMin = customYearMin.value;
    if (customYearMax.value) filterData.yearMax = customYearMax.value;
    if (selectedGenres.value.length > 0) filterData.genres = selectedGenres.value.join(',');
    if (selectedTags.value.length > 0) filterData.tags = selectedTags.value.join(',');

    // Only track if there are active filters
    if (Object.keys(filterData).length > 0) {
      umami.track('filter', filterData);
    }
  }

  // If in search mode, re-search with the same query but updated filters
  if (isSearchMode.value && currentSearchQuery.value) {
    router.push({ query: toQuery({ mode: 'search', query: currentSearchQuery.value }) });

    initialLoading.value = true;
    searchPage.value = 1;
    animeList.value = await searchAnime(currentSearchQuery.value, 1);
    initialLoading.value = false;
    return;
  }

  // Browse mode: update the URL and let the route.query watcher run the reload.
  // The push is the single load trigger — fetching here as well made the watcher
  // fire on the same push and fetch a second time, with the two loads racing to
  // set animeList/currentOffset.
  //
  // Bail before touching anything when the change is a no-op (query identical):
  // raising the loading flag for a push that won't navigate would unmount and
  // remount the whole grid for nothing.
  const query = toQuery();
  if (router.resolve({ query }).fullPath === route.fullPath) return;

  // Raise the loading flag BEFORE pushing so the infinite-scroll observer can't
  // slip a stale-offset loadMore into the push→watcher gap (the watcher's
  // loadInitialAnime then keeps it raised through the fetch). If the navigation
  // still doesn't land (aborted by a competing navigation), no watcher reload
  // is coming — lower the flag again so the grid stays up.
  initialLoading.value = true;
  const failure = await router.push({ query });
  if (failure) initialLoading.value = false;
};

const searchAnime = async (query: string, page: number = 1) => {
  try {
    const params: Record<string, string | number | boolean | string[]> = {
      q: query,
      limit: searchPerPage,
      from: (page - 1) * searchPerPage,
      includeAdult: includeAdult.value,
    };

    // Add type filter if present (null = all types)
    if (currentType.value) {
      params.type = currentType.value;
    }

    // Layer the shared filter dimensions (format, era, sort/order, season, score, episodes).
    // Note: /search/unified intentionally does not receive genres/tags.
    Object.assign(params, buildSearchParams());

    const response = await api<SearchUnifiedResponse>('/search/unified', { params });
    if (response.success) {
      searchTotal.value = response.total?.anime || 0;
      return response.results?.anime || [];
    }
    return [];
  } catch {
    return [];
  }
};

const loadInitialAnime = async () => {
  initialLoading.value = true;
  currentOffset.value = 0;
  hasMoreResults.value = true;
  const results = await fetchRandomAnime(18, 0);
  animeList.value = results;
  currentOffset.value = results.length;
  hasMoreResults.value = results.length >= 18; // If we got less than requested, we're at the end
  initialLoading.value = false;
};

const loadMore = async () => {
  // Don't load more if in search mode, already loading, no more results, or at cap
  if (loadingMore.value || isSearchMode.value || !hasMoreResults.value || animeList.value.length >= 500) return;

  loadingMore.value = true;
  const previousLength = animeList.value.length;
  const newAnime = await fetchRandomAnime(18, currentOffset.value);
  if (newAnime.length > 0) {
    animeList.value = mergeUniqueAnime(animeList.value, newAnime);
    currentOffset.value += newAnime.length;
    const appendedCount = animeList.value.length - previousLength;
    hasMoreResults.value = newAnime.length >= 18 && appendedCount > 0;
  } else {
    // No more results
    hasMoreResults.value = false;
  }
  loadingMore.value = false;
};

const handleSearch = async (query: string) => {
  // Skip if already searching for the same query (prevents duplicate analytics)
  if (isSearchMode.value && currentSearchQuery.value === query) return;

  initialLoading.value = true;
  isSearchMode.value = true;
  currentSearchQuery.value = query;

  searchPage.value = 1;

  router.push({ query: toQuery({ mode: 'search', query }) });

  // Track search event in Umami
  const umami =
    typeof window !== 'undefined' ? (window as typeof globalThis & { umami?: UmamiTracker }).umami : undefined;
  if (umami) {
    umami.track('search', { query });
  }

  animeList.value = await searchAnime(query, 1);
  initialLoading.value = false;
};

const onSearchPageChange = async (page: number) => {
  searchPage.value = page;
  initialLoading.value = true;

  // Update URL with page param
  router.push({
    query: {
      ...route.query,
      page: page > 1 ? String(page) : undefined,
    },
  });

  animeList.value = await searchAnime(currentSearchQuery.value, page);
  initialLoading.value = false;

  // Scroll to top of results
  window.scrollTo({ top: 0, behavior: 'smooth' });
};

const handleClearSearch = async () => {
  // Title click while already browsing: just re-roll the feed in place, keeping
  // the URL (and base-view state) untouched.
  if (!isSearchMode.value && !route.query.q) {
    loadInitialAnime();
    return;
  }

  isSearchMode.value = false;
  currentSearchQuery.value = '';

  // Dropping `q` changes the query, so the route.query watcher performs the
  // browse reload (fetching here too would double-load, as in onFilterChange).
  // Same flag dance as onFilterChange: block stale loadMore during the gap.
  initialLoading.value = true;
  const failure = await router.push({ query: toQuery() });
  if (failure) initialLoading.value = false;
};

onMounted(async () => {
  document.title = 'Discover Anime - Anigraph';

  const searchQuery = route.query.q as string;
  let observer: IntersectionObserver | null = null;

  // Register cleanup FIRST, before any await
  onBeforeUnmount(() => {
    if (observer) {
      observer.disconnect();
    }
  });

  // Fetch available genres/tags in parallel — only the filter dropdowns need
  // them, so the grid's first paint shouldn't wait a round trip for options.
  void fetchFilters();

  // Restore all filter dimensions (sort, type, format, era, genres, tags, excludes, season, score, episodes)
  restoreFromQuery(route.query);

  // Default the browse feed (base or filtered) to the personalized "For You"
  // order for eligible logged-in users, unless the URL pins an explicit sort or
  // it's a text search. Falls back silently. Eligibility is session-cached
  // (usePersonalization), so repeat mounts skip the round trip entirely.
  if (!searchQuery && !route.query.sort) {
    try {
      await whenAuthResolved(); // wait for the boot auth check, no refetch
      if (isAuthenticated.value && (await fetchEligibility())) {
        currentSort.value = 'for-you';
      }
    } catch {
      // keep default sort
    }
  }

  if (searchQuery) {
    const pageParam = parseInt(route.query.page as string) || 1;
    searchPage.value = pageParam;
    isSearchMode.value = true;
    currentSearchQuery.value = searchQuery;
    animeList.value = await searchAnime(searchQuery, pageParam);
    initialLoading.value = false;
  } else {
    await loadInitialAnime();
  }

  await nextTick();

  // Now set up the observer
  if (sentinel.value) {
    observer = new IntersectionObserver(
      ([entry]) => {
        // Only trigger if not in search mode, not initially loading, and has more results
        if (entry.isIntersecting && !isSearchMode.value && !initialLoading.value && hasMoreResults.value) {
          loadMore();
        }
      },
      { rootMargin: '400px' },
    );

    observer.observe(sentinel.value);
  }
});

// Watch for route query changes to update filters when navigating between filtered views
watch(
  () => route.query,
  async (newQuery, oldQuery) => {
    // Only react if query actually changed (avoid infinite loops)
    if (JSON.stringify(newQuery) === JSON.stringify(oldQuery)) return;

    // Update all filter dimensions from the new query parameters
    restoreFromQuery(newQuery);

    // Handle search vs browse mode
    const searchQuery = newQuery.q as string;
    if (searchQuery) {
      const page = parseInt(newQuery.page as string) || 1;
      // If only the page changed, don't re-trigger full handleSearch
      if (isSearchMode.value && currentSearchQuery.value === searchQuery && searchPage.value === page) return;
      if (isSearchMode.value && currentSearchQuery.value === searchQuery && searchPage.value !== page) {
        // Page change only
        searchPage.value = page;
        initialLoading.value = true;
        animeList.value = await searchAnime(searchQuery, page);
        initialLoading.value = false;
      } else {
        searchPage.value = page;
        await handleSearch(searchQuery);
      }
    } else {
      // Reset to browse mode. The stale grid stays rendered (dimmed) until the
      // fresh results land — loadInitialAnime replaces animeList wholesale.
      isSearchMode.value = false;
      currentOffset.value = 0;
      hasMoreResults.value = true;
      await loadInitialAnime();
    }
  },
  { deep: true },
);
</script>

<style scoped>
.masonry-page {
  background-color: var(--color-bg);
  min-height: 100dvh;
  padding-bottom: 120px; /* Bottom for search bar */
}

.page-title-section {
  display: flex;
  flex-direction: column;
  gap: 2px;
  flex-shrink: 0;
}

.page-title-gradient {
  background: var(--gradient-primary);
  -webkit-background-clip: text;
  -webkit-text-fill-color: transparent;
  background-clip: text;
}

.title-dropdown {
  cursor: pointer;
  border-radius: 8px;
  padding: 4px 8px;
  margin: -4px -8px;
  transition: background-color 0.2s ease;
}

.title-dropdown:hover {
  background-color: rgba(var(--color-primary-rgb), 0.08);
}

@media (max-width: 600px) {
  .masonry-page {
    padding-bottom: 100px;
  }
}

/* Desktop Filters dropdown: cap height so long genre/tag lists scroll inside the menu. */
.filter-menu-card {
  max-height: 70vh;
  overflow-y: auto;
}

/* Mobile fullscreen filter dialog: header + scrollable body + pinned action button. */
.mobile-filter-card {
  display: flex;
  flex-direction: column;
  height: 100%;
}

.filter-sheet-body {
  flex: 1 1 auto;
  overflow-y: auto;
}

.toolbar-section {
  position: relative;
  z-index: 1;
}

.grid-section {
  position: relative;
  z-index: 2;
  overflow: visible;
}

/* Refresh-in-place: dim the stale grid and block clicks while fresh results
   load, instead of unmounting/remounting the whole scroller. */
.grid-section--refreshing {
  pointer-events: none;
}

.grid-section--refreshing > :not(.grid-refresh-overlay) {
  opacity: 0.4;
  transition: opacity 0.2s ease;
}

/* Zero-height sticky wrapper keeps the spinner in the viewport regardless of
   how deep the user has scrolled the (still-mounted) grid. */
.grid-refresh-overlay {
  position: sticky;
  top: 40vh;
  z-index: 3;
  display: flex;
  justify-content: center;
  height: 0;
  overflow: visible;
}

.grid-section :deep(.vue-recycle-scroller),
.grid-section :deep(.vue-recycle-scroller__item-wrapper),
.grid-section :deep(.vue-recycle-scroller__item-view) {
  overflow: visible !important;
}

.loading-container {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  min-height: 80vh;
  color: var(--color-text);
}

.empty-state-inline {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 48px 24px;
  color: var(--color-text);
  max-width: 1200px;
  margin: 0 auto;
  background-color: rgba(var(--color-surface-rgb), 0.3);
  border-radius: var(--radius-lg);
  border: 1px solid var(--color-primary-border);
}

.loading-more {
  display: flex;
  justify-content: center;
  align-items: center;
  padding: 32px;
  width: 100%;
}

/* Glow for search bar on homepage */
.masonry-page :deep(.floating-search-input .v-field) {
  box-shadow:
    0 0 20px rgba(var(--color-primary-rgb), 0.5),
    0 0 40px rgba(var(--color-primary-rgb), 0.3),
    0 8px 32px rgba(0, 0, 0, 0.4) !important;
  border: 1px solid rgba(var(--color-primary-rgb), 0.4);
  transition:
    box-shadow 0.3s ease,
    border-color 0.3s ease;
}

/* Enhanced glow on hover and focus */
.masonry-page :deep(.floating-search-input .v-field:hover),
.masonry-page :deep(.floating-search-input .v-field--focused) {
  box-shadow:
    0 0 25px rgba(var(--color-primary-rgb), 0.7),
    0 0 50px rgba(var(--color-primary-rgb), 0.4),
    0 8px 32px rgba(0, 0, 0, 0.4) !important;
  border: 1px solid rgba(var(--color-primary-rgb), 0.6);
}
</style>
