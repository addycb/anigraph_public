<template>
  <v-app>
    <AppBar />

    <v-main>
      <v-container fluid>
        <!-- Toolbar: Title + Filters + Card Size -->
        <ViewToolbar v-model:card-size="cardSize" :show-sort="false" :show-year-markers="false">
          <template #left>
            <div class="d-flex align-center flex-wrap" style="gap: 8px">
              <div class="page-title-section">
                <div class="d-flex align-center">
                  <v-icon color="primary" size="28" class="mr-2">mdi-trophy</v-icon>
                  <h1 class="text-h5 font-weight-bold mb-0">Top Rated</h1>
                </div>
                <p class="text-caption text-medium-emphasis ml-9 mb-0">Highest rated anime and manga of all time</p>
              </div>
              <v-divider vertical class="mx-2 d-none d-sm-flex" style="height: 40px" />

              <!-- Type Filter -->
              <v-select
                v-model="selectedType"
                :items="typeOptions"
                label="Type"
                variant="outlined"
                density="compact"
                hide-details
                style="min-width: 100px; max-width: 100px"
                @update:model-value="applyFilters"
              />

              <!-- Format Filter -->
              <v-select
                v-model="currentFormat"
                :items="formatOptions"
                label="Format"
                clearable
                variant="outlined"
                density="compact"
                hide-details
                style="min-width: 115px; max-width: 150px"
                @update:model-value="applyFilters"
              />

              <!-- Era Filter -->
              <v-select
                v-model="selectedEra"
                :items="eraOptions"
                label="Era"
                clearable
                variant="outlined"
                density="compact"
                hide-details
                style="min-width: 145px; max-width: 180px"
                @update:model-value="applyFilters"
              />

              <!-- Genres (include) -->
              <v-autocomplete
                v-model="selectedGenres"
                :items="includeGenreItems"
                label="Genres"
                autocomplete="off"
                variant="outlined"
                density="compact"
                multiple
                chips
                closable-chips
                clearable
                hide-details
                style="min-width: 180px; max-width: 250px"
                @update:model-value="applyFilters"
              >
                <template #chip="{ props: chipProps, item }">
                  <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
                </template>
              </v-autocomplete>

              <!-- Tags (include) -->
              <v-autocomplete
                v-model="selectedTags"
                :items="includeTagItems"
                label="Tags"
                autocomplete="off"
                variant="outlined"
                density="compact"
                multiple
                chips
                closable-chips
                clearable
                hide-details
                style="min-width: 180px; max-width: 250px"
                @update:model-value="applyFilters"
              >
                <template #chip="{ props: chipProps, item }">
                  <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
                </template>
              </v-autocomplete>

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
                  style="min-width: 110px; max-width: 120px"
                  @update:model-value="applyFilters"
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
                  style="min-width: 110px; max-width: 120px"
                  @update:model-value="applyFilters"
                />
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
                      @change="applyFilters"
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
                Filters<template v-if="panelFilterCount"> ({{ panelFilterCount }})</template>
              </v-btn>
            </div>
          </template>
        </ViewToolbar>

        <!-- Mobile filter dialog (fullscreen; excludes + advanced, primary filters wrap inline above) -->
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
                v-model:exclude-genres="excludedGenres"
                v-model:exclude-tags="excludedTags"
                v-model:season="selectedSeason"
                v-model:score="scoreRange"
                v-model:episodes-min="episodesMin"
                v-model:episodes-max="episodesMax"
                :available-genres="availableGenres"
                :available-tags="availableTags"
                @change="applyFilters"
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

        <!-- Loading State -->
        <v-row v-if="loading" class="mt-n2">
          <v-col cols="12" class="text-center py-12">
            <v-progress-circular indeterminate color="primary" size="64" />
            <p class="text-h6 mt-4">Loading top rated...</p>
          </v-col>
        </v-row>

        <!-- Results Grid (Virtual Scroll) -->
        <template v-else-if="animeList.length > 0">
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
        </template>

        <!-- No Results -->
        <v-row v-else class="mt-n2">
          <v-col cols="12" class="text-center py-12">
            <v-icon size="64" color="grey">mdi-filter-remove-outline</v-icon>
            <p class="text-h6 mt-4">No results found</p>
            <p class="text-body-1 text-medium-emphasis">Try adjusting your filters</p>
          </v-col>
        </v-row>
      </v-container>

      <!-- Infinite Scroll Sentinel -->
      <div ref="sentinel" class="loading-more">
        <v-progress-circular v-if="loadingMore" indeterminate color="primary" size="48" />
      </div>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount, nextTick } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { useDisplay } from 'vuetify';
import { useCardSize } from '@/composables/useCardSize';
import { useSettings } from '@/composables/useSettings';
import { useVirtualGrid } from '@/composables/useVirtualGrid';
import { useAnimeFilters } from '@/composables/useAnimeFilters';
import { api, type ApiResponse } from '@/utils/api';
import { FORMAT_LABELS } from '@/utils/formatters';
import type { AnimeSummary } from '@/types/entities';
import type { GenresTagsResponse } from '@/types/api';

type PopularResponse = ApiResponse<AnimeSummary[]>;

// Composables
const { cardSize, cardColSize } = useCardSize('small');
const { includeAdult } = useSettings();
const { mobile } = useDisplay();
const route = useRoute();
const router = useRouter();

const sentinel = ref<HTMLElement | null>(null);
const loading = ref(true);
const loadingMore = ref(false);
const animeList = ref<AnimeSummary[]>([]);
const hasMore = ref(true);
const offset = ref(0);
const limit = 24;

// Virtual grid rows
const { rows: animeRows } = useVirtualGrid(animeList, cardColSize);

// Shared filter state + param/URL building. Top Rated forces sort: 'top', so it syncs every
// dimension except sort/order. See useAnimeFilters.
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
  currentType,
  currentFormat,
  buildPopularParams,
  toQuery,
  restoreFromQuery,
  hasActiveFilters,
  clearAll,
} = useAnimeFilters();

// Restore filters from URL query params. Top Rated owns its sort (sort: 'top'), so only
// sort/order are omitted; all other dimensions round-trip through the URL.
restoreFromQuery(route.query, { omit: ['sort', 'order'] });

// 'all' sentinel maps to the composable's null (= no type filter)
const selectedType = computed({
  get: () => currentType.value ?? 'all',
  set: value => {
    currentType.value = value === 'all' ? null : value;
  },
});

// Available options for genres and tags
const availableGenres = ref<string[]>([]);
const availableTags = ref<string[]>([]);

const typeOptions = [
  { title: 'Anime', value: 'anime' },
  { title: 'Manga', value: 'manga' },
  { title: 'All', value: 'all' },
];

const animeFormatOptions = ['TV', 'MOVIE', 'OVA', 'ONA', 'SPECIAL', 'TV_SHORT', 'MUSIC'].map(f => ({
  title: FORMAT_LABELS[f],
  value: f,
}));

const mangaFormatOptions = ['MANGA', 'NOVEL', 'ONE_SHOT'].map(f => ({
  title: FORMAT_LABELS[f],
  value: f,
}));

const formatOptions = computed(() => {
  if (selectedType.value === 'anime') {
    return animeFormatOptions;
  } else if (selectedType.value === 'manga') {
    return mangaFormatOptions;
  } else {
    return [...animeFormatOptions, ...mangaFormatOptions];
  }
});

const eraOptions = [
  { title: 'Pre-1960s', value: 'pre-1960' },
  { title: '1960s-1980s', value: '1960s-1980s' },
  { title: '1990s-2000s', value: '1990s-2000s' },
  { title: '2010s', value: '2010s' },
  { title: '2020s', value: '2020s' },
  { title: 'Custom Range', value: 'custom' },
];

const loadGenresAndTags = async () => {
  try {
    const response = await api<GenresTagsResponse>('/anime/genres-tags', {
      params: { includeAdult: includeAdult.value },
    });
    if (response.success) {
      availableGenres.value = response.genres || [];
      availableTags.value = response.tags || [];
    }
  } catch (error) {
    console.error('Error loading genres and tags:', error);
  }
};

const fetchTopRated = async (append = false) => {
  if (append) {
    loadingMore.value = true;
  } else {
    loading.value = true;
    offset.value = 0;
    animeList.value = [];
  }

  try {
    const params: Record<string, string | number | boolean | string[]> = {
      sort: 'top',
      limit,
      offset: offset.value,
    };

    // Top Rated has no 'all types' suppression — just send the selected type when set
    if (currentType.value) params.type = currentType.value;

    // Layer the shared filter dimensions (format, era, genres, tags; score/season/episodes
    // stay at their defaults here and are omitted)
    Object.assign(params, buildPopularParams());

    params.includeAdult = includeAdult.value;

    const response = await api<PopularResponse>('/anime/popular', { params });

    if (response.success) {
      const results = response.data;
      if (append) {
        animeList.value = [...animeList.value, ...results];
      } else {
        animeList.value = results;
      }
      hasMore.value = results.length >= limit;
    }
  } catch (error) {
    console.error('Error fetching top rated:', error);
  } finally {
    loading.value = false;
    loadingMore.value = false;
  }
};

const updateUrlQuery = () => {
  // Top Rated owns its sort (sort: 'top'); everything else syncs. includeAdult is a global
  // setting, not a per-page URL param here.
  router.replace({ query: toQuery({ omit: ['sort', 'order', 'includeAdult'] }) });
};

const applyFilters = () => {
  updateUrlQuery();
  fetchTopRated(false);
};

// Inline include lists drop anything currently excluded (include/exclude are mutually exclusive).
const includeGenreItems = computed(() => availableGenres.value.filter(g => !excludedGenres.value.includes(g)));
const includeTagItems = computed(() => availableTags.value.filter(t => !excludedTags.value.includes(t)));

// Filters menu (desktop) / bottom sheet (mobile) open state
const filtersOpen = ref(false);

const seasonOptions = [
  { title: 'Winter', value: 'WINTER' },
  { title: 'Spring', value: 'SPRING' },
  { title: 'Summer', value: 'SUMMER' },
  { title: 'Fall', value: 'FALL' },
];

const scoreChanged = computed(() => scoreRange.value[0] !== 0 || scoreRange.value[1] !== 100);

// Count of dimensions that live in the Filters panel (excludes + advanced).
const panelFilterCount = computed(() => {
  let n = 0;
  if (excludedGenres.value.length > 0) n++;
  if (excludedTags.value.length > 0) n++;
  if (selectedSeason.value) n++;
  if (scoreChanged.value) n++;
  if (episodesMin.value || episodesMax.value) n++;
  return n;
});

const eraLabel = (value: string) => eraOptions.find(o => o.value === value)?.title || value;
const seasonLabel = (value: string) => seasonOptions.find(o => o.value === value)?.title || value;

const activeFilterSummary = computed(() => {
  let n = panelFilterCount.value;
  if (selectedEra.value) n++;
  if (selectedGenres.value.length > 0) n++;
  if (selectedTags.value.length > 0) n++;
  return n === 1 ? '1 filter active' : `${n} filters active`;
});

const clearAllFilters = () => {
  clearAll();
  applyFilters();
};

const removeGenre = (g: string) => {
  selectedGenres.value = selectedGenres.value.filter(x => x !== g);
  applyFilters();
};
const removeTag = (t: string) => {
  selectedTags.value = selectedTags.value.filter(x => x !== t);
  applyFilters();
};
const removeExcludeGenre = (g: string) => {
  excludedGenres.value = excludedGenres.value.filter(x => x !== g);
  applyFilters();
};
const removeExcludeTag = (t: string) => {
  excludedTags.value = excludedTags.value.filter(x => x !== t);
  applyFilters();
};
const removeFilter = (dim: 'era' | 'season' | 'score' | 'episodes') => {
  if (dim === 'era') selectedEra.value = null;
  else if (dim === 'season') selectedSeason.value = null;
  else if (dim === 'score') scoreRange.value = [0, 100];
  else if (dim === 'episodes') {
    episodesMin.value = null;
    episodesMax.value = null;
  }
  applyFilters();
};

const loadMore = () => {
  offset.value += limit;
  fetchTopRated(true);
};

// Watch for type changes and clear format if not available for the new type
// (era → custom-year clearing is handled inside useAnimeFilters)
watch(currentType, () => {
  if (currentFormat.value) {
    const availableFormatValues = formatOptions.value.map(opt => opt.value);
    if (!availableFormatValues.includes(currentFormat.value)) {
      currentFormat.value = null;
    }
  }
});

onMounted(async () => {
  let observer: IntersectionObserver | null = null;

  onBeforeUnmount(() => {
    if (observer) observer.disconnect();
  });

  loadGenresAndTags();
  await fetchTopRated();
  await nextTick();

  if (sentinel.value) {
    observer = new IntersectionObserver(
      ([entry]) => {
        if (entry.isIntersecting && !loading.value && !loadingMore.value && hasMore.value) {
          loadMore();
        }
      },
      { rootMargin: '400px' },
    );
    observer.observe(sentinel.value);
  }
});
</script>

<style scoped>
.page-title-section {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.loading-more {
  display: flex;
  justify-content: center;
  padding: 24px 0;
  min-height: 48px;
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
</style>
