<template>
  <section v-if="loading || hasAnyItems" class="model-picks-surface">
    <div class="model-picks-header">
      <div>
        <p class="model-picks-kicker mb-1">More to try</p>
        <h2 class="text-h5 mb-1">More Like This</h2>
        <p class="model-picks-subtitle mb-0">
          {{ subtitle }}
        </p>
      </div>
      <div class="model-picks-actions">
        <RouterLink
          v-if="mode === 'shelf' && shelfClusterId !== undefined"
          :to="`/shelves/${shelfClusterId}`"
          class="model-picks-shelf-link"
          @mouseenter.once="prefetchRoute(`/shelves/${shelfClusterId}`)"
          @focus.once.capture="prefetchRoute(`/shelves/${shelfClusterId}`)"
        >
          <v-icon size="16">mdi-view-grid-outline</v-icon>
          Open shelf
        </RouterLink>
        <div v-if="hasShelfItems && hasDirectItems" class="model-picks-toggle-wrap">
          <v-btn-toggle v-model="mode" mandatory density="comfortable" variant="tonal" class="model-picks-toggle">
            <v-btn value="shelf">Same shelf</v-btn>
            <v-btn value="direct">Closest match</v-btn>
          </v-btn-toggle>
        </div>
      </div>
    </div>

    <div v-if="loading && activeItems.length === 0" class="text-center py-8">
      <v-progress-circular indeterminate color="primary" size="44" />
      <p class="text-body-2 mt-3">Loading recommendations...</p>
    </div>

    <div v-else-if="activeItems.length === 0" class="model-picks-empty">
      No close matches were available for this title yet. Try the same shelf view instead.
    </div>

    <v-row v-else class="model-picks-grid">
      <v-col
        v-for="item in pagedItems"
        :key="`${mode}-${item.anilistId}`"
        cols="6"
        sm="4"
        md="3"
        lg="2"
        class="model-picks-col"
      >
        <AnimeCard :anime="item" reserve-metadata-space />
      </v-col>

      <v-col
        v-for="i in itemsPerPage - pagedItems.length"
        :key="`${mode}-placeholder-${i}`"
        cols="6"
        sm="4"
        md="3"
        lg="2"
        class="model-picks-col"
        style="visibility: hidden"
      >
        <div class="model-picks-placeholder"></div>
      </v-col>
    </v-row>

    <v-row v-if="totalPages > 1" class="mt-4">
      <v-col cols="12" class="d-flex justify-center align-center flex-column">
        <v-pagination v-model="page" :length="totalPages" :total-visible="paginationVisible" />
      </v-col>
    </v-row>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { useDisplay } from 'vuetify';
import AnimeCard from '~/components/AnimeCard.vue';
import { getAnimeModelPicks } from '~/utils/api';
import { prefetchRoute } from '~/router';
import type { ModelPicksItem } from '~/types/api';

const props = defineProps<{
  animeId: string | number;
}>();

const { smAndUp } = useDisplay();
const { includeAdult } = useSettings();

const mode = ref<'shelf' | 'direct'>('shelf');
const loading = ref(false);
const shelfItems = ref<ModelPicksItem[]>([]);
const directItems = ref<ModelPicksItem[]>([]);
const page = ref(1);
const itemsPerPage = 6;
const paginationVisible = computed(() => (smAndUp.value ? 5 : 3));

const normalizeCardItems = (items: ModelPicksItem[]) =>
  items.map(item => ({
    ...item,
    coverImage:
      item.coverImage ??
      item.coverImage_extraLarge ??
      item.coverImage_large ??
      item.coverImage_medium ??
      item.image ??
      undefined,
    averageScore: item.averageScore ?? undefined,
    format: item.format ?? undefined,
    seasonYear: item.seasonYear ?? undefined,
    description: item.description ?? undefined,
  }));

const activeItems = computed(() => normalizeCardItems(mode.value === 'shelf' ? shelfItems.value : directItems.value));
const hasAnyItems = computed(() => shelfItems.value.length > 0 || directItems.value.length > 0);
const hasShelfItems = computed(() => shelfItems.value.length > 0);
const hasDirectItems = computed(() => directItems.value.length > 0);
const shelfClusterId = computed(() => shelfItems.value.find(item => item.clusterId !== undefined)?.clusterId);
const subtitle = computed(() => {
  if (hasShelfItems.value && hasDirectItems.value) {
    return 'Same shelf groups by category; closest match finds one-to-one picks.';
  }
  if (hasShelfItems.value) {
    return 'A wider set of lookalikes from the same shelf.';
  }
  if (hasDirectItems.value) {
    return 'The closest one-to-one matches available for this title.';
  }
  return 'Recommendations will appear here when similar titles are available.';
});

const totalPages = computed(() => Math.ceil(activeItems.value.length / itemsPerPage));
const pagedItems = computed(() => {
  const start = (page.value - 1) * itemsPerPage;
  return activeItems.value.slice(start, start + itemsPerPage);
});

const fetchItems = async () => {
  loading.value = true;
  try {
    const response = await getAnimeModelPicks(props.animeId, includeAdult.value);
    shelfItems.value = response.success ? response.data.shelf : [];
    directItems.value = response.success ? response.data.direct : [];
    if (mode.value === 'shelf' && shelfItems.value.length === 0 && directItems.value.length > 0) {
      mode.value = 'direct';
    } else if (mode.value === 'direct' && directItems.value.length === 0 && shelfItems.value.length > 0) {
      mode.value = 'shelf';
    }
  } catch {
    shelfItems.value = [];
    directItems.value = [];
  } finally {
    loading.value = false;
  }
};

watch(
  [() => props.animeId, includeAdult],
  () => {
    page.value = 1;
    fetchItems();
  },
  { immediate: true },
);

watch(mode, () => {
  page.value = 1;
});

defineExpose({ hasAnyItems, loading });
</script>

<style scoped>
.model-picks-surface {
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.98), rgba(253, 251, 247, 0.98));
  border: 1px solid rgba(99, 70, 43, 0.14);
  border-radius: var(--radius-lg);
  padding: 18px 20px 16px;
  box-shadow: var(--shadow-xs);
  position: relative;
}

.model-picks-surface::before {
  content: '';
  position: absolute;
  inset: 0 0 auto 0;
  height: 4px;
  border-radius: var(--radius-lg) var(--radius-lg) 0 0;
  background: linear-gradient(90deg, #a78b69, #d0b598 55%, rgba(208, 181, 152, 0.25));
}

.model-picks-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 16px;
}

.model-picks-kicker {
  color: rgba(74, 53, 34, 0.68);
  font-size: 0.73rem;
  font-weight: 700;
  letter-spacing: 0.12em;
  text-transform: uppercase;
}

.model-picks-subtitle {
  color: rgba(74, 53, 34, 0.74);
  max-width: 46rem;
}

.model-picks-toggle-wrap {
  max-width: 100%;
  overflow-x: auto;
  overflow-y: hidden;
  scrollbar-width: thin;
}

.model-picks-actions {
  align-items: center;
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  justify-content: flex-end;
  max-width: 100%;
}

.model-picks-shelf-link {
  align-items: center;
  background: rgba(var(--v-theme-primary), 0.08);
  border: 1px solid rgba(var(--v-theme-primary), 0.18);
  border-radius: 6px;
  color: rgb(var(--v-theme-primary));
  display: inline-flex;
  font-size: 0.82rem;
  font-weight: 700;
  gap: 5px;
  min-height: 36px;
  padding: 0 12px;
  text-decoration: none;
  white-space: nowrap;
}

.model-picks-shelf-link:hover {
  background: rgba(var(--v-theme-primary), 0.12);
}

.model-picks-toggle {
  display: inline-flex;
  flex-wrap: nowrap;
}

.model-picks-toggle-wrap :deep(.v-btn-toggle) {
  display: inline-flex;
  flex-wrap: nowrap;
  border: 1px solid rgba(99, 70, 43, 0.16);
  background: rgba(255, 255, 255, 0.7);
}

.v-theme--dark .model-picks-surface {
  background: linear-gradient(180deg, rgba(var(--color-surface-rgb), 0.98), rgba(var(--color-bg-rgb), 0.98));
  border-color: var(--color-primary-border);
}

.v-theme--dark .model-picks-surface::before {
  background: var(--gradient-accent-bar);
}

.v-theme--dark .model-picks-kicker,
.v-theme--dark .model-picks-subtitle,
.v-theme--dark .model-picks-empty {
  color: var(--color-text-muted);
}

.v-theme--dark .model-picks-toggle-wrap :deep(.v-btn-toggle) {
  border-color: var(--color-primary-border);
  background: rgba(var(--color-surface-rgb), 0.7);
}

.model-picks-grid {
  margin-top: 0;
}

.model-picks-col {
  padding-bottom: 6px !important;
}

.model-picks-surface :deep(.v-col) {
  padding-top: 6px;
}

.model-picks-surface :deep(.v-pagination) {
  margin-top: 2px;
}

.model-picks-surface :deep(.v-pagination__item),
.model-picks-surface :deep(.v-pagination__next),
.model-picks-surface :deep(.v-pagination__prev) {
  box-shadow: none;
}

.model-picks-placeholder {
  aspect-ratio: 0.7;
  width: 100%;
}

.model-picks-empty {
  color: rgba(74, 53, 34, 0.74);
  padding: 12px 2px 6px;
}

@media (max-width: 700px) {
  .model-picks-surface {
    padding: 18px;
  }

  .model-picks-header {
    flex-direction: column;
    align-items: flex-start;
  }

  .model-picks-actions {
    justify-content: flex-start;
  }

  .model-picks-toggle {
    display: inline-flex;
  }

  .model-picks-toggle :deep(.v-btn) {
    white-space: nowrap;
  }
}
</style>
