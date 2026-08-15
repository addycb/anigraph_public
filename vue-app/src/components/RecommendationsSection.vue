<template>
  <section class="recommendations-surface">
    <div class="recommendations-header">
      <div>
        <p class="recommendations-kicker mb-1">Next picks</p>
        <h2 class="text-h5 mb-0">{{ isManga ? 'What to Read Next' : 'What to Watch Next' }}</h2>
      </div>
      <v-chip size="small" variant="tonal" color="primary"> Platform recommendations </v-chip>
    </div>

    <div v-if="loading && recommendations.length === 0" class="text-center py-8">
      <v-progress-circular indeterminate color="primary" size="44" />
      <p class="text-body-2 mt-3">Loading recommendations...</p>
    </div>

    <div v-else-if="!loading && recommendations.length === 0" class="text-center py-8">
      <v-icon size="44" color="grey-lighten-1">mdi-information-outline</v-icon>
      <p class="text-body-1 mt-3">No recommendations available.</p>
    </div>

    <v-row v-else class="recommendations-grid">
      <v-col v-for="rec in recommendations" :key="rec.anilistId" cols="6" sm="4" md="2" lg="2">
        <AnimeCard
          :anime="{
            anilistId: rec.anilistId,
            title: rec.title,
            coverImage: rec.coverImage,
            averageScore: rec.averageScore ?? undefined,
            format: rec.format ?? undefined,
            seasonYear: rec.seasonYear ?? undefined,
            description: rec.description ?? undefined,
          }"
          reserve-metadata-space
        />
      </v-col>

      <v-col
        v-for="i in itemsPerPage - recommendations.length"
        :key="`placeholder-${i}`"
        cols="6"
        sm="4"
        md="2"
        lg="2"
        style="visibility: hidden"
      >
        <div class="recommendation-placeholder"></div>
      </v-col>
    </v-row>

    <div v-if="pagination.totalPages > 1" class="d-flex justify-center mt-4">
      <v-pagination v-model="page" :length="pagination.totalPages" :total-visible="paginationVisible" />
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { useDisplay } from 'vuetify';
import AnimeCard from '~/components/AnimeCard.vue';
import { api, type ApiResponse } from '~/utils/api-core';
import { isMangaFormat } from '~/utils/formatters';

interface RecommendationItem {
  anilistId: string;
  title: string;
  coverImage?: string | null;
  averageScore?: number | null;
  format?: string | null;
  seasonYear?: number | null;
  description?: string | null;
}

type RecommendationResponse = ApiResponse<{
  recommendations: RecommendationItem[];
  pagination: {
    total: number;
  };
}>;

const props = defineProps<{
  animeId: string | number;
  format?: string | null;
}>();

const isManga = computed(() => isMangaFormat(props.format));

const { smAndUp } = useDisplay();
const paginationVisible = computed(() => (smAndUp.value ? 5 : 3));
const itemsPerPage = 6;

const page = ref(1);
const loading = ref(false);
const recommendations = ref<RecommendationItem[]>([]);
const pagination = ref({
  total: 0,
  totalPages: 0,
});

const fetchRecommendations = async () => {
  loading.value = true;
  try {
    const response = await api<RecommendationResponse>(
      `/anime/${encodeURIComponent(String(props.animeId))}/recommendations`,
      {
        params: {
          page: String(page.value),
          limit: String(itemsPerPage),
        },
      },
    );

    if (response.success) {
      recommendations.value = response.data.recommendations;
      pagination.value = {
        total: response.data.pagination.total,
        totalPages: Math.ceil(response.data.pagination.total / itemsPerPage),
      };
    } else {
      recommendations.value = [];
      pagination.value = { total: 0, totalPages: 0 };
    }
  } catch {
    recommendations.value = [];
    pagination.value = { total: 0, totalPages: 0 };
  } finally {
    loading.value = false;
  }
};

watch(
  () => props.animeId,
  () => {
    // Resetting page past 1 fires the page watcher's fetch; fetching here too
    // would issue the same request twice.
    if (page.value !== 1) {
      page.value = 1;
    } else {
      fetchRecommendations();
    }
  },
  { immediate: true },
);

watch(page, () => {
  fetchRecommendations();
});
</script>

<style scoped>
.recommendations-surface {
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.98), rgba(253, 251, 247, 0.98));
  border: 1px solid rgba(99, 70, 43, 0.14);
  border-radius: var(--radius-lg);
  padding: 18px 20px 14px;
  box-shadow: var(--shadow-xs);
  position: relative;
}

.recommendations-surface::before {
  content: '';
  position: absolute;
  inset: 0 0 auto 0;
  height: 4px;
  border-radius: var(--radius-lg) var(--radius-lg) 0 0;
  background: var(--gradient-accent-bar);
}

.recommendations-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 18px;
}

.recommendations-kicker {
  color: rgba(74, 53, 34, 0.68);
  font-size: 0.73rem;
  font-weight: 700;
  letter-spacing: 0.12em;
  text-transform: uppercase;
}

.recommendations-grid {
  margin-top: 0;
}

.recommendations-surface :deep(.v-col) {
  padding-top: 6px;
  padding-bottom: 6px;
}

.recommendations-surface :deep(.v-pagination) {
  margin-top: 2px;
}

.recommendations-surface :deep(.v-pagination__item),
.recommendations-surface :deep(.v-pagination__next),
.recommendations-surface :deep(.v-pagination__prev) {
  box-shadow: none;
}

.recommendation-placeholder {
  aspect-ratio: 0.7;
  width: 100%;
}

@media (max-width: 700px) {
  .recommendations-surface {
    padding: 18px;
  }

  .recommendations-header {
    flex-direction: column;
    align-items: flex-start;
  }
}
</style>
