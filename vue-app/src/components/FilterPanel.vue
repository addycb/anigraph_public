<template>
  <div class="filter-panel">
    <!-- Primary controls: only rendered in `full` mode (mobile sheet), since on
         desktop these live inline in the toolbar. -->
    <template v-if="full">
      <div class="filter-panel__section">
        <label class="filter-panel__label">Era</label>
        <v-select
          v-model="era"
          :items="eraOptions"
          placeholder="Any era"
          clearable
          variant="outlined"
          density="compact"
          hide-details
          @update:model-value="emitChange"
        />
        <div v-if="era === 'custom'" class="d-flex align-center mt-2" style="gap: 8px">
          <v-text-field
            v-model.number="yearMin"
            label="Year From"
            type="number"
            variant="outlined"
            density="compact"
            hide-details
            :min="1940"
            :max="2030"
            @update:model-value="emitChange"
          />
          <v-text-field
            v-model.number="yearMax"
            label="Year To"
            type="number"
            variant="outlined"
            density="compact"
            hide-details
            :min="1940"
            :max="2030"
            @update:model-value="emitChange"
          />
        </div>
      </div>

      <div class="filter-panel__section">
        <label class="filter-panel__label">Genres</label>
        <v-autocomplete
          v-model="genres"
          :items="includeGenreItems"
          :loading="loadingFilters"
          placeholder="Add genres"
          autocomplete="off"
          variant="outlined"
          density="compact"
          multiple
          chips
          closable-chips
          clearable
          hide-details
          @update:model-value="emitChange"
        >
          <template #chip="{ props: chipProps, item }">
            <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
          </template>
        </v-autocomplete>
      </div>

      <div class="filter-panel__section">
        <label class="filter-panel__label">Tags</label>
        <v-autocomplete
          v-model="tags"
          :items="includeTagItems"
          :loading="loadingFilters"
          placeholder="Add tags"
          autocomplete="off"
          variant="outlined"
          density="compact"
          multiple
          chips
          closable-chips
          clearable
          hide-details
          @update:model-value="emitChange"
        >
          <template #chip="{ props: chipProps, item }">
            <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
          </template>
        </v-autocomplete>
      </div>
    </template>

    <!-- Exclusion controls (always shown). -->
    <div class="filter-panel__section">
      <label class="filter-panel__label">
        <v-icon size="16" color="error" class="mr-1">mdi-cancel</v-icon>
        Exclude genres
      </label>
      <v-autocomplete
        v-model="excludeGenres"
        :items="excludeGenreItems"
        :loading="loadingFilters"
        placeholder="Add genres to hide"
        autocomplete="off"
        variant="outlined"
        density="compact"
        multiple
        chips
        closable-chips
        clearable
        hide-details
        @update:model-value="emitChange"
      >
        <template #chip="{ props: chipProps, item }">
          <v-chip v-bind="chipProps" :text="item.title" size="small" color="error" variant="tonal" />
        </template>
      </v-autocomplete>
    </div>

    <div class="filter-panel__section">
      <label class="filter-panel__label">
        <v-icon size="16" color="error" class="mr-1">mdi-cancel</v-icon>
        Exclude tags
      </label>
      <v-autocomplete
        v-model="excludeTags"
        :items="excludeTagItems"
        :loading="loadingFilters"
        placeholder="Add tags to hide"
        autocomplete="off"
        variant="outlined"
        density="compact"
        multiple
        chips
        closable-chips
        clearable
        hide-details
        @update:model-value="emitChange"
      >
        <template #chip="{ props: chipProps, item }">
          <v-chip v-bind="chipProps" :text="item.title" size="small" color="error" variant="tonal" />
        </template>
      </v-autocomplete>
    </div>

    <!-- Advanced filters (always shown). -->
    <div class="filter-panel__section">
      <label class="filter-panel__label">Season</label>
      <v-select
        v-model="season"
        :items="seasonOptions"
        placeholder="Any season"
        variant="outlined"
        density="compact"
        clearable
        hide-details
        @update:model-value="emitChange"
      />
    </div>

    <div class="filter-panel__section">
      <label class="filter-panel__label">
        Score Range
        <span class="text-caption text-medium-emphasis ml-2">{{ score[0] }} - {{ score[1] }}</span>
      </label>
      <v-range-slider
        v-model="score"
        :min="0"
        :max="100"
        :step="1"
        color="primary"
        thumb-label
        hide-details
        class="mt-2"
        @end="emitChange"
      />
    </div>

    <div class="filter-panel__section">
      <label class="filter-panel__label">Episode Count</label>
      <div class="d-flex align-center" style="gap: 8px">
        <v-text-field
          v-model.number="episodesMin"
          label="Min"
          type="number"
          variant="outlined"
          density="compact"
          hide-details
          :min="1"
          @update:model-value="emitChange"
        />
        <v-text-field
          v-model.number="episodesMax"
          label="Max"
          type="number"
          variant="outlined"
          density="compact"
          hide-details
          :min="1"
          @update:model-value="emitChange"
        />
      </div>
    </div>

    <!-- Sort (only in full mode, where the inline sort control is hidden). -->
    <div v-if="full && showSort" class="filter-panel__section">
      <label class="filter-panel__label">Sort</label>
      <div class="d-flex align-center" style="gap: 8px">
        <v-select
          v-model="sort"
          :items="sortOptions"
          variant="outlined"
          density="compact"
          hide-details
          @update:model-value="emitChange"
        />
        <v-btn
          v-if="sort !== 'random'"
          icon
          color="primary"
          variant="tonal"
          density="compact"
          :title="order === 'desc' ? 'Descending' : 'Ascending'"
          @click="toggleOrder"
        >
          <v-icon>{{ order === 'desc' ? 'mdi-arrow-down' : 'mdi-arrow-up' }}</v-icon>
        </v-btn>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue';

interface SelectOption {
  title: string;
  value: string;
}

const props = withDefaults(
  defineProps<{
    availableGenres: string[];
    availableTags: string[];
    loadingFilters?: boolean;
    // When true (mobile bottom-sheet), also render era/genres/tags/sort. On desktop the
    // panel is the secondary surface (excludes + advanced) because those live inline.
    full?: boolean;
    showSort?: boolean;
    sortOptions?: SelectOption[];
  }>(),
  {
    loadingFilters: false,
    full: false,
    showSort: false,
    sortOptions: () => [
      { title: 'Random', value: 'random' },
      { title: 'Score', value: 'score' },
      { title: 'Year', value: 'year' },
      { title: 'Title', value: 'title' },
    ],
  },
);

const emit = defineEmits<{ change: [] }>();

// Two-way bound filter dimensions (parent owns the state via useAnimeFilters).
const era = defineModel<string | null>('era');
const yearMin = defineModel<number | null>('yearMin');
const yearMax = defineModel<number | null>('yearMax');
const genres = defineModel<string[]>('genres', { default: () => [] });
const tags = defineModel<string[]>('tags', { default: () => [] });
const excludeGenres = defineModel<string[]>('excludeGenres', { default: () => [] });
const excludeTags = defineModel<string[]>('excludeTags', { default: () => [] });
const season = defineModel<string | null>('season');
const score = defineModel<[number, number]>('score', { default: () => [0, 100] });
const episodesMin = defineModel<number | null>('episodesMin');
const episodesMax = defineModel<number | null>('episodesMax');
const sort = defineModel<string>('sort', { default: 'random' });
const order = defineModel<'asc' | 'desc'>('order', { default: 'desc' });

const eraOptions: SelectOption[] = [
  { title: 'Pre-1960s', value: 'pre-1960' },
  { title: '1960s-1980s', value: '1960s-1980s' },
  { title: '1990s-2000s', value: '1990s-2000s' },
  { title: '2010s', value: '2010s' },
  { title: '2020s', value: '2020s' },
  { title: 'Custom Range', value: 'custom' },
];

const seasonOptions: SelectOption[] = [
  { title: 'Winter', value: 'WINTER' },
  { title: 'Spring', value: 'SPRING' },
  { title: 'Summer', value: 'SUMMER' },
  { title: 'Fall', value: 'FALL' },
];

// Keep include/exclude mutually exclusive: a genre can't be both required and hidden.
const includeGenreItems = computed(() => props.availableGenres.filter(g => !excludeGenres.value.includes(g)));
const excludeGenreItems = computed(() => props.availableGenres.filter(g => !genres.value.includes(g)));
const includeTagItems = computed(() => props.availableTags.filter(t => !excludeTags.value.includes(t)));
const excludeTagItems = computed(() => props.availableTags.filter(t => !tags.value.includes(t)));

const emitChange = () => emit('change');

const toggleOrder = () => {
  order.value = order.value === 'desc' ? 'asc' : 'desc';
  emitChange();
};
</script>

<style scoped>
.filter-panel {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.filter-panel__section {
  display: flex;
  flex-direction: column;
}

.filter-panel__label {
  font-size: 0.8125rem;
  font-weight: 600;
  color: rgba(var(--color-text-rgb), 0.75);
  margin-bottom: 6px;
  display: flex;
  align-items: center;
}
</style>
