<template>
  <section v-if="loading || items.length > 0" class="collab-surface">
    <div class="collab-header">
      <div>
        <p class="collab-kicker mb-1">Behavioral picks</p>
        <h2 class="text-h5 mb-1">Watched By Similar Viewers</h2>
        <p class="collab-subtitle mb-0">Based on collaborative watch patterns rather than tags or descriptions.</p>
      </div>
      <v-chip size="small" variant="tonal" color="secondary"> Collaborative filtering </v-chip>
    </div>

    <div v-if="loading && items.length === 0" class="text-center py-8">
      <v-progress-circular indeterminate color="secondary" size="44" />
      <p class="text-body-2 mt-3">Loading viewer-pattern matches...</p>
    </div>

    <v-row v-else class="collab-grid">
      <v-col v-for="item in pagedItems" :key="item.anilistId" cols="6" sm="4" md="3" lg="2" class="collab-col">
        <AnimeCard :anime="item" reserve-metadata-space />
        <div class="collab-meta text-caption text-medium-emphasis">
          <span>{{ Math.round((item.similarity ?? 0) * 100) }}% match</span>
        </div>
      </v-col>

      <v-col
        v-for="i in itemsPerPage - pagedItems.length"
        :key="`collab-placeholder-${i}`"
        cols="6"
        sm="4"
        md="3"
        lg="2"
        class="collab-col"
        style="visibility: hidden"
      >
        <div class="collab-placeholder"></div>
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
import { getAnimeCollaborative } from '~/utils/api';
import type { CollaborativeAnimeResponse } from '~/types/api';

const props = defineProps<{
  animeId: string | number;
}>();

const { smAndUp } = useDisplay();
const { includeAdult } = useSettings();

const itemsPerPage = 6;
const fetchLimit = 30;
const page = ref(1);
const loading = ref(false);
const items = ref<CollaborativeAnimeResponse[]>([]);

const paginationVisible = computed(() => (smAndUp.value ? 5 : 3));

const cardItems = computed(() =>
  items.value.map(item => ({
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
  })),
);

const totalPages = computed(() => Math.ceil(cardItems.value.length / itemsPerPage));

const pagedItems = computed(() => {
  const start = (page.value - 1) * itemsPerPage;
  return cardItems.value.slice(start, start + itemsPerPage);
});

const fetchItems = async () => {
  loading.value = true;
  try {
    const response = await getAnimeCollaborative(props.animeId, fetchLimit, includeAdult.value);
    items.value = response.success ? response.data : [];
    if (page.value > Math.max(1, totalPages.value)) {
      page.value = 1;
    }
  } catch {
    items.value = [];
    page.value = 1;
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

const hasAnyItems = computed(() => items.value.length > 0);
defineExpose({ hasAnyItems, loading });
</script>

<style scoped>
.collab-surface {
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.98), rgba(253, 251, 247, 0.98));
  border: 1px solid rgba(99, 70, 43, 0.14);
  border-radius: var(--radius-lg);
  padding: 18px 20px 16px;
  box-shadow: var(--shadow-xs);
  position: relative;
}

.collab-surface::before {
  content: '';
  position: absolute;
  inset: 0 0 auto 0;
  height: 4px;
  border-radius: var(--radius-lg) var(--radius-lg) 0 0;
  background: linear-gradient(90deg, #a78b69, #d0b598 55%, rgba(208, 181, 152, 0.25));
}

.collab-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 16px;
}

.collab-kicker {
  color: rgba(74, 53, 34, 0.68);
  font-size: 0.73rem;
  font-weight: 700;
  letter-spacing: 0.12em;
  text-transform: uppercase;
}

.collab-subtitle {
  color: rgba(74, 53, 34, 0.74);
  max-width: 46rem;
}

.collab-grid {
  margin-top: 0;
}

.collab-meta {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 28px;
  padding: 8px 10px 0;
  text-align: center;
}

.collab-col {
  padding-bottom: 28px !important;
}

.collab-surface :deep(.v-col) {
  padding-top: 6px;
}

.collab-surface :deep(.v-pagination) {
  margin-top: 2px;
}

.collab-surface :deep(.v-pagination__item),
.collab-surface :deep(.v-pagination__next),
.collab-surface :deep(.v-pagination__prev) {
  box-shadow: none;
}

.collab-placeholder {
  aspect-ratio: 0.7;
  width: 100%;
}

@media (max-width: 700px) {
  .collab-surface {
    padding: 18px;
  }

  .collab-header {
    flex-direction: column;
    align-items: flex-start;
  }
}
</style>
