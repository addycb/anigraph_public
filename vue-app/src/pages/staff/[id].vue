<template>
  <v-app>
    <AppBar clickable-title />

    <v-main>
      <!-- Loading State -->
      <v-container v-if="loading" class="text-center py-12">
        <v-progress-circular indeterminate color="primary" size="64" />
        <p class="text-h6 mt-4">Loading staff details...</p>
      </v-container>

      <!-- Error State -->
      <v-container v-else-if="error" class="text-center py-12">
        <v-icon size="64" color="error">mdi-alert-circle</v-icon>
        <p class="text-h6 mt-4">{{ error }}</p>
        <v-btn color="primary" class="mt-4" to="/"> Return Home </v-btn>
      </v-container>

      <!-- Main Content -->
      <v-container v-else-if="staff" fluid class="staff-detail-container">
        <!-- Sticky Jump Nav -->
        <transition name="nav-slide">
          <div v-if="showStickyNav" class="sticky-jump-nav">
            <div class="jump-nav-inner">
              <a href="#hero" class="jump-link" @click.prevent="scrollToSection('hero')">Overview</a>
              <a href="#works" class="jump-link" @click.prevent="scrollToSection('works')">Works</a>
              <a
                v-if="staff?.sakugabooruTag"
                :href="`https://www.sakugabooru.com/post?tags=${encodeURIComponent(staff.sakugabooruTag)}`"
                target="_blank"
                rel="noopener noreferrer"
                class="jump-link"
                >Sakuga ↗</a
              >
            </div>
          </div>
        </transition>

        <!-- Scroll Sections -->
        <div class="scroll-sections">
          <!-- Section 1: Staff Hero -->
          <div id="hero" ref="heroRef">
            <StaffHero :staff="staff" />
          </div>

          <!-- Section 2: Filmography -->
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
                  @update:model-value="calculateFilterCounts"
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
                <div v-if="hasActiveFilters" class="mb-3">
                  <div class="d-flex align-center justify-space-between mb-2">
                    <span class="text-caption text-medium-emphasis"
                      >{{ filteredFilmographyCount }} of {{ totalFilmographyCount }} credits</span
                    >
                    <v-btn variant="text" size="x-small" @click="clearAllFilters">Clear All</v-btn>
                  </div>
                  <div class="d-flex flex-wrap" style="gap: 4px">
                    <v-chip
                      v-for="category in selectedCategories"
                      :key="`selected-category-${category}`"
                      size="small"
                      closable
                      :color="categoryColors[category]"
                      @click:close="toggleCategoryFilter(category)"
                    >
                      {{ getCategoryLabel(category) }}
                    </v-chip>
                    <v-chip
                      v-for="genre in selectedGenres"
                      :key="`selected-${genre}`"
                      size="small"
                      closable
                      color="primary"
                      @click:close="toggleGenreFilter(genre)"
                    >
                      {{ genre }}
                    </v-chip>
                    <v-chip
                      v-for="tag in selectedTags"
                      :key="`selected-${tag}`"
                      size="small"
                      closable
                      color="secondary"
                      @click:close="toggleTagFilter(tag)"
                    >
                      {{ tag }}
                    </v-chip>
                  </div>
                  <v-divider class="mt-3" />
                </div>

                <!-- Roles -->
                <div v-if="sortedCategories.length > 0" class="mb-3">
                  <h4 class="text-subtitle-2 text-medium-emphasis mb-2">Roles</h4>
                  <div class="d-flex flex-wrap" style="gap: 6px">
                    <v-chip
                      v-for="category in sortedCategories"
                      :key="category"
                      :color="categoryColors[category]"
                      size="small"
                      class="cursor-pointer"
                      :variant="selectedCategories.includes(category) ? 'flat' : 'tonal'"
                      :disabled="
                        !fullDataLoaded ||
                        loadingFilterCounts ||
                        (hasActiveFilters &&
                          !selectedCategories.includes(category) &&
                          (filterCounts.categories[category] ?? 0) === 0)
                      "
                      @click="toggleCategoryFilter(category)"
                    >
                      <v-icon v-if="selectedCategories.includes(category)" start size="small">mdi-check</v-icon>
                      {{ getCategoryLabel(category) }}
                      <span v-if="hasActiveFilters && filterCounts.categories[category] !== undefined" class="ml-1">
                        ({{ filterCounts.categories[category] }})
                      </span>
                      <span v-else class="ml-1"> ({{ categoryCounts[category] || 0 }}) </span>
                    </v-chip>
                  </div>
                </div>

                <!-- Genres -->
                <FilterSection
                  v-if="visibleGenreStats.length > 0"
                  title="Top Genres"
                  :items="visibleGenreStats"
                  :selected-items="selectedGenres"
                  :filter-counts="filterCounts.genres"
                  :loading-counts="!fullDataLoaded || loadingFilterCounts"
                  :has-active-filters="hasActiveFilters"
                  :limit="10"
                  chip-size="small"
                  chip-variant="outlined"
                  selected-class="selected-genre-filter"
                  section-class="mb-3"
                  @toggle="toggleGenreFilter"
                />

                <!-- Tags -->
                <FilterSection
                  v-if="staff.tagStats && staff.tagStats.length > 0"
                  title="Common Themes"
                  :items="staff.tagStats"
                  :selected-items="selectedTags"
                  :filter-counts="filterCounts.tags"
                  :loading-counts="!fullDataLoaded || loadingFilterCounts"
                  :has-active-filters="hasActiveFilters"
                  :limit="10"
                  chip-size="small"
                  chip-variant="tonal"
                  selected-class="selected-tag-filter"
                  @toggle="toggleTagFilter"
                />
              </v-card-text>
            </v-card>

            <v-row>
              <template
                v-for="(item, idx) in activeFilmography"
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
                  <YearCard :year="item.year" :count="item.count" count-label="credit" :continued="item.continued" />
                </v-col>
                <!-- Credit Card -->
                <v-col
                  v-else-if="!item.isSpacer && !item.isYearMarker && item.anime"
                  cols="12"
                  sm="6"
                  md="4"
                  :lg="cardColSize"
                >
                  <AnimeCard
                    :anime="item.anime"
                    :role="item.role"
                    :show-season="true"
                    :show-year="!showYearMarkers || sortBy !== 'year'"
                    compact-layout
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
import { FORMAT_LABELS } from '@/utils/formatters';
import { STAFF_CATEGORIES, CATEGORY_TO_GROUP, CATEGORY_COLORS as categoryColors } from '@/utils/staffCategories';
import { filterAdultContent, filterAdultGenres } from '@/utils/contentFilters';
import { sortByYearAndScore } from '@/utils/sorting';
import { paginateWithYearMarkers, type SlotItem } from '@/utils/yearMarkers';
import { useSettings } from '@/composables/useSettings';
import { useSortable } from '@/composables/useSortable';
import { useCardSize } from '@/composables/useCardSize';
import { useAuth } from '@/composables/useAuth';
import { usePersonalization } from '@/composables/usePersonalization';
import { useRerank } from '@/composables/useRerank';
import type { AnimeSummary, RankedTag, StaffSummary } from '@/types/entities';

interface StaffFilmographyCredit {
  anime?: AnimeSummary & { format?: string | null };
  category?: string;
  role?: string | null;
  isYearMarker?: false;
  isSpacer?: false;
}

interface Clip {
  postId: number | string;
  fileUrl?: string;
  fileExt?: string | null;
  previewUrl?: string;
  rating?: string | null;
}

interface StaffPageData extends StaffSummary {
  filmography?: StaffFilmographyCredit[];
  totalFilmography?: number;
  categories?: string[];
  genreStats?: Array<{ name: string; count: number }>;
  tagStats?: Array<{ name: string; count: number }>;
  sakugabooruPosts?: Clip[];
}

type StaffPageResponse = ApiResponse<StaffPageData>;

const route = useRoute();
const { smAndUp } = useDisplay();
const paginationVisible = computed(() => (smAndUp.value ? 7 : 4));
const { includeAdult } = useSettings();
const staffId = computed(() => route.params.id as string);

// ── Data Fetching (two-phase) ──
const staffResponse = ref<StaffPageResponse | null>(null);
const pending = ref(false);
const fetchError = ref<string | null>(null);
const fullDataLoaded = ref(false);

let fetchGeneration = 0;

async function fetchStaff() {
  if (!staffId.value) return;
  const thisGeneration = ++fetchGeneration;
  const id = encodeURIComponent(staffId.value);

  pending.value = true;
  fullDataLoaded.value = false;
  fetchError.value = null;

  // Phase 1: fast initial load with first 24 items
  try {
    const resp = await api<StaffPageResponse>(`/staff/${id}`, { params: { limit: '24' } });
    if (thisGeneration !== fetchGeneration) return;
    staffResponse.value = resp;
  } catch (e: unknown) {
    if (thisGeneration !== fetchGeneration) return;
    fetchError.value = e instanceof Error ? e.message : 'Failed to load staff details';
    pending.value = false;
    return;
  }
  pending.value = false;

  // Phase 2: load full filmography only if Phase 1 was truncated
  const phase1Count = staffResponse.value?.data?.filmography?.length ?? 0;
  const totalCount = staffResponse.value?.data?.totalFilmography ?? 0;
  if (phase1Count < totalCount) {
    try {
      const full = await api<StaffPageResponse>(`/staff/${id}`);
      if (thisGeneration !== fetchGeneration) return;
      staffResponse.value = full;
    } catch {
      return;
    }
  }
  if (thisGeneration === fetchGeneration) {
    fullDataLoaded.value = true;
  }
}

onMounted(fetchStaff);
watch(staffId, fetchStaff);

const staff = computed(() => (staffResponse.value?.success ? staffResponse.value.data : null));
const loading = computed(() => pending.value);
const error = computed(() => {
  if (fetchError.value) return fetchError.value || 'Failed to load staff details';
  if (staffResponse.value && !staffResponse.value.success) return 'Failed to load staff details';
  return '';
});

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

const loadRerankOrder = async () => {
  const ids = baseFilteredFilmography.value
    .map(c => Number(c.anime?.anilistId))
    .filter(id => Number.isFinite(id) && id > 0);
  rerankOrder.value = await fetchRerankOrder([...new Set(ids)]);
  if (!rerankOrder.value && sortBy.value === 'for-you') {
    sortBy.value = 'year';
  }
};

watch(sortBy, val => {
  if (val === 'for-you' && !rerankOrder.value) loadRerankOrder();
});
watch(
  () => fullDataLoaded.value,
  loaded => {
    if (loaded && sortBy.value === 'for-you') loadRerankOrder();
  },
);

// ── Card size state ──
const { cardSize, cardColSize, cardsPerRow, showYearMarkers } = useCardSize();

const showFilters = ref(false);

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

// ── Filter state ──
const selectedGenres = ref<string[]>([]);
const selectedTags = ref<string[]>([]);
const selectedCategories = ref<string[]>([]);
const selectedFormat = ref('');
const filterCounts = ref<{
  genres: Record<string, number>;
  tags: Record<string, number>;
  categories: Record<string, number>;
}>({ genres: {}, tags: {}, categories: {} });
const loadingFilterCounts = ref(false);

const getCategoryLabel = (categoryKey: string) => {
  const category = STAFF_CATEGORIES.find(cat => cat.key === categoryKey);
  return category?.title_en || 'Other';
};

// ── Available formats ──
const availableFormats = computed(() => {
  if (!baseFilteredFilmography.value.length) return [];
  const counts: Record<string, number> = {};
  baseFilteredFilmography.value.forEach(credit => {
    const fmt = credit.anime?.format;
    if (fmt) counts[fmt] = (counts[fmt] || 0) + 1;
  });
  return Object.entries(counts)
    .sort((a, b) => b[1] - a[1])
    .map(([value, count]) => ({ value, title: FORMAT_LABELS[value] || value, count }));
});

// ── Check if any filters are active ──
const hasActiveFilters = computed(() => {
  return (
    selectedGenres.value.length > 0 ||
    selectedTags.value.length > 0 ||
    selectedFormat.value !== '' ||
    selectedCategories.value.length > 0
  );
});

const visibleGenreStats = computed(() =>
  (staff.value?.genreStats || []).filter(genre => filterAdultGenres([genre.name], includeAdult.value).length > 0),
);

// ── Filtered filmography based on adult content setting ──
const baseFilteredFilmography = computed<StaffFilmographyCredit[]>(() => {
  if (!staff.value?.filmography) return [];
  return filterAdultContent(staff.value.filmography, includeAdult.value);
});

// ── Category counts ──
const categoryCounts = computed(() => {
  const counts: Record<string, number> = {};
  baseFilteredFilmography.value.forEach(credit => {
    const category = credit.category || 'other';
    counts[category] = (counts[category] || 0) + 1;
  });
  return counts;
});

// ── Sorted categories ──
const sortedCategories = computed(() => {
  if (!staff.value?.categories) return [];
  return [...staff.value.categories].sort((a: string, b: string) => {
    const countA = categoryCounts.value[a] || 0;
    const countB = categoryCounts.value[b] || 0;
    if (countA !== countB) return countB - countA;
    const groupA = CATEGORY_TO_GROUP[a] || 'other';
    const groupB = CATEGORY_TO_GROUP[b] || 'other';
    if (groupA !== groupB) return groupA.localeCompare(groupB);
    return a.localeCompare(b);
  });
});

// ── Calculate filter counts ──
const calculateFilterCounts = () => {
  if (!staff.value) return;

  loadingFilterCounts.value = true;

  try {
    const checkGenres = visibleGenreStats.value.map(g => g.name);
    const checkTags = staff.value.tagStats?.map(t => t.name) || [];
    const checkCategories = staff.value.categories || [];

    if (checkGenres.length === 0 && checkTags.length === 0 && checkCategories.length === 0) {
      loadingFilterCounts.value = false;
      return;
    }

    const counts = {
      genres: {} as Record<string, number>,
      tags: {} as Record<string, number>,
      categories: {} as Record<string, number>,
    };

    checkGenres.forEach((g: string) => (counts.genres[g] = 0));
    checkTags.forEach((t: string) => (counts.tags[t] = 0));
    checkCategories.forEach((c: string) => (counts.categories[c] = 0));

    const filteredCount = sortedFilmography.value.length;
    const curSelectedGenres = selectedGenres.value;
    const curSelectedTags = selectedTags.value;
    const curSelectedCategories = selectedCategories.value;
    const curFormat = selectedFormat.value;

    const prepared = baseFilteredFilmography.value.map(credit => {
      const genreSet = new Set<string>(filterAdultGenres(credit.anime?.genres, includeAdult.value));
      const tagSet = new Set<string>(credit.anime?.tags?.map((t: RankedTag) => t.name) || []);
      const category = credit.category || 'other';
      const format = credit.anime?.format;
      const formatMatch = !curFormat || format === curFormat;
      return { genreSet, tagSet, category, formatMatch };
    });

    const passesGenreFilter =
      curSelectedGenres.length === 0
        ? prepared.map(() => true)
        : prepared.map(p => curSelectedGenres.every(g => p.genreSet.has(g)));

    const passesTagFilter =
      curSelectedTags.length === 0
        ? prepared.map(() => true)
        : prepared.map(p => curSelectedTags.every(t => p.tagSet.has(t)));

    const passesCategoryFilter =
      curSelectedCategories.length === 0
        ? prepared.map(() => true)
        : prepared.map(p => curSelectedCategories.includes(p.category));

    checkGenres.forEach((genre: string) => {
      if (curSelectedGenres.includes(genre)) {
        counts.genres[genre] = filteredCount;
        return;
      }
      let count = 0;
      for (let i = 0; i < prepared.length; i++) {
        const p = prepared[i];
        if (
          p.formatMatch &&
          passesTagFilter[i] &&
          passesCategoryFilter[i] &&
          passesGenreFilter[i] &&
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
          p.formatMatch &&
          passesGenreFilter[i] &&
          passesCategoryFilter[i] &&
          passesTagFilter[i] &&
          p.tagSet.has(tag)
        ) {
          count++;
        }
      }
      counts.tags[tag] = count;
    });

    checkCategories.forEach((category: string) => {
      if (curSelectedCategories.includes(category)) {
        counts.categories[category] = filteredCount;
        return;
      }
      let count = 0;
      for (let i = 0; i < prepared.length; i++) {
        const p = prepared[i];
        if (
          p.formatMatch &&
          passesGenreFilter[i] &&
          passesTagFilter[i] &&
          (passesCategoryFilter[i] || p.category === category)
        ) {
          count++;
        }
      }
      counts.categories[category] = count;
    });

    filterCounts.value = counts;
  } finally {
    loadingFilterCounts.value = false;
  }
};

// ── Toggle filters ──
const toggleGenreFilter = (genre: string) => {
  const index = selectedGenres.value.indexOf(genre);
  if (index === -1) {
    selectedGenres.value = [...selectedGenres.value, genre];
  } else {
    selectedGenres.value = selectedGenres.value.filter(g => g !== genre);
  }
  calculateFilterCounts();
};

const toggleTagFilter = (tag: string) => {
  const index = selectedTags.value.indexOf(tag);
  if (index === -1) {
    selectedTags.value = [...selectedTags.value, tag];
  } else {
    selectedTags.value = selectedTags.value.filter(t => t !== tag);
  }
  calculateFilterCounts();
};

const toggleCategoryFilter = (category: string) => {
  const index = selectedCategories.value.indexOf(category);
  if (index === -1) {
    selectedCategories.value = [...selectedCategories.value, category];
  } else {
    selectedCategories.value = selectedCategories.value.filter(c => c !== category);
  }
  calculateFilterCounts();
};

const clearAllFilters = () => {
  selectedGenres.value = [];
  selectedTags.value = [];
  selectedCategories.value = [];
  selectedFormat.value = '';
  calculateFilterCounts();
};

// ── Filtered filmography ──
const getFilteredFilmography = (filmography: StaffFilmographyCredit[]) => {
  if (!hasActiveFilters.value) return filmography;

  return filmography.filter(credit => {
    const animeGenres = filterAdultGenres(credit.anime?.genres, includeAdult.value);
    const animeTags = credit.anime?.tags?.map((t: RankedTag) => t.name) || [];
    const animeFormat = credit.anime?.format;
    const creditCategory = credit.category || 'other';

    const genreMatch = selectedGenres.value.length === 0 || selectedGenres.value.every(g => animeGenres.includes(g));
    const tagMatch = selectedTags.value.length === 0 || selectedTags.value.every(t => animeTags.includes(t));
    const categoryMatch = selectedCategories.value.length === 0 || selectedCategories.value.includes(creditCategory);
    const formatMatch = !selectedFormat.value || animeFormat === selectedFormat.value;

    return genreMatch && tagMatch && categoryMatch && formatMatch;
  });
};

const sortedFilmography = computed<StaffFilmographyCredit[]>(() => {
  if (!baseFilteredFilmography.value.length) return [];
  const filteredFilmography = getFilteredFilmography(baseFilteredFilmography.value);
  if (sortBy.value === 'for-you' && rerankOrder.value) {
    const order = rerankOrder.value;
    return [...filteredFilmography].sort((a, b) => {
      const ra = order.get(Number(a.anime?.anilistId)) ?? Number.MAX_SAFE_INTEGER;
      const rb = order.get(Number(b.anime?.anilistId)) ?? Number.MAX_SAFE_INTEGER;
      return ra - rb;
    });
  }
  return sortByYearAndScore(filteredFilmography, sortBy.value as 'year' | 'score', sortOrder.value);
});

// ── Pagination ──
const SLOTS_PER_PAGE = 24;
const currentPage = ref(1);

const paginatedPages = computed<Array<Array<SlotItem<StaffFilmographyCredit>>> | null>(() => {
  if (sortBy.value !== 'year' || !showYearMarkers.value) return null;
  return paginateWithYearMarkers(sortedFilmography.value, cardsPerRow.value, SLOTS_PER_PAGE);
});

const totalPages = computed(() => {
  if (paginatedPages.value) return Math.max(1, paginatedPages.value.length);
  return Math.max(1, Math.ceil(sortedFilmography.value.length / SLOTS_PER_PAGE));
});

const activeFilmography = computed<Array<SlotItem<StaffFilmographyCredit>>>(() => {
  if (paginatedPages.value) return paginatedPages.value[currentPage.value - 1] || [];
  const start = (currentPage.value - 1) * SLOTS_PER_PAGE;
  return sortedFilmography.value.slice(start, start + SLOTS_PER_PAGE);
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

// ── Reset page when filters or sort changes ──
watch(
  [selectedGenres, selectedTags, selectedCategories, selectedFormat, sortBy, sortOrder],
  () => {
    currentPage.value = 1;
  },
  { deep: true },
);

// ── Total and filtered counts ──
const totalFilmographyCount = computed(() => {
  if (!fullDataLoaded.value && staff.value?.totalFilmography) return staff.value.totalFilmography;
  return baseFilteredFilmography.value.length;
});
const filteredFilmographyCount = computed(() => {
  if (!hasActiveFilters.value) return totalFilmographyCount.value;
  return sortedFilmography.value.length;
});

// ── Reset filters when staff changes ──
watch(staffId, () => {
  selectedGenres.value = [];
  selectedTags.value = [];
  selectedCategories.value = [];
  showStickyNav.value = false;
});

// ── Watch for staff data loading ──
watch(
  () => staff.value,
  newStaff => {
    if (newStaff) calculateFilterCounts();
  },
);

watch(
  [selectedGenres, selectedTags, includeAdult],
  () => {
    if (staff.value) calculateFilterCounts();
  },
  { deep: true },
);

// ── Set page title ──
watchEffect(() => {
  const title = staff.value ? staff.value.name_en || staff.value.name_ja || 'Unknown Staff' : 'Loading...';
  document.title = title + ' - Anigraph';
});
</script>

<style scoped>
.staff-detail-container {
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
[id='samples'] {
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

.cursor-pointer {
  cursor: pointer;
}

.selected-genre-filter {
  background-color: rgb(var(--v-theme-secondary)) !important;
  color: rgb(var(--v-theme-on-secondary)) !important;
  border-color: rgb(var(--v-theme-secondary)) !important;
  font-weight: 600;
}

.selected-genre-filter :deep(.v-icon) {
  color: rgb(var(--v-theme-on-secondary)) !important;
}

.selected-tag-filter {
  background-color: rgb(var(--v-theme-accent)) !important;
  color: rgb(var(--v-theme-on-accent)) !important;
  font-weight: 600;
}

.selected-tag-filter :deep(.v-icon) {
  color: rgb(var(--v-theme-on-accent)) !important;
}
</style>
