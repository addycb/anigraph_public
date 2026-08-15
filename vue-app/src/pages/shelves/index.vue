<template>
  <v-app>
    <AppBar clickable-title />

    <v-main class="shelves-page">
      <v-container fluid class="shelves-content">
        <div class="shelves-header">
          <div>
            <p class="section-kicker mb-2">Collaborative shelves</p>
            <h1 class="text-h4 font-weight-bold mb-2">Shelves</h1>
            <div class="header-status-row">
              <p class="text-body-2 text-medium-emphasis mb-0">
                {{ headerText }}
              </p>
              <v-chip
                v-if="!includeAdult"
                to="/settings?highlight=adult"
                size="x-small"
                color="warning"
                variant="tonal"
                prepend-icon="mdi-eye-off-outline"
                class="adult-setting-chip"
              >
                Adult content hidden
              </v-chip>
            </div>
          </div>
        </div>

        <div v-if="loading" class="state-block">
          <v-progress-circular indeterminate color="primary" size="44" />
          <p class="text-body-2 mt-3">Loading shelves...</p>
        </div>

        <div v-else-if="error" class="state-block">
          <v-icon size="44" color="error">mdi-alert-circle</v-icon>
          <p class="text-body-1 mt-3">{{ error }}</p>
          <v-btn color="primary" variant="tonal" class="mt-2" @click="fetchClusters"> Try Again </v-btn>
        </div>

        <div v-else-if="clusters.length === 0" class="state-block">
          <v-icon size="44" color="grey">mdi-view-grid-outline</v-icon>
          <p class="text-body-1 mt-3">No shelves are available yet.</p>
        </div>

        <div v-else class="shelf-list">
          <div v-for="cluster in clusters" :key="cluster.id" class="shelf-section">
            <div class="shelf-section__header">
              <div>
                <p class="section-kicker mb-1">Collaborative shelf</p>
                <h2 class="text-h6 mb-1">Shelf {{ cluster.id }}</h2>
                <p class="shelf-count mb-0">{{ cluster.size }} titles</p>
              </div>
              <RouterLink :to="`/shelves/${cluster.id}`" class="shelf-open-link">
                Open shelf
                <v-icon size="22" class="shelf-row__chevron">mdi-chevron-right</v-icon>
              </RouterLink>
            </div>

            <div v-if="cluster.representative.length > 0" class="shelf-row__cards">
              <div v-for="item in visibleRepresentatives(cluster)" :key="item.anilistId" class="shelf-card">
                <AnimeCard :anime="cardItem(item)" reserve-metadata-space disable-hover />
              </div>
            </div>

            <div v-else class="shelf-row__empty">
              <div class="shelf-row__empty-inner">
                <v-icon size="28" class="shelf-row__empty-icon">mdi-eye-off-outline</v-icon>
                <div class="shelf-row__empty-copy">
                  <div class="shelf-row__empty-title">Previews hidden by adult content setting.</div>
                  <RouterLink to="/settings?highlight=adult" class="settings-link"> Change adult content setting </RouterLink>
                </div>
              </div>
            </div>
          </div>
        </div>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import { RouterLink } from 'vue-router';
import AnimeCard from '@/components/AnimeCard.vue';
import { getClusters } from '@/utils/api-anime';
import { useSettings } from '@/composables/useSettings';
import type { ClusterSummary, ModelPicksItem } from '@/types/api';

const { includeAdult } = useSettings();

const loading = ref(false);
const error = ref('');
const clusters = ref<ClusterSummary[]>([]);

const headerText = computed(() => {
  const count = clusters.value.length;
  if (count === 0) return 'Browse the current collaborative filtering clusters.';
  return `${count} shelves from the current collaborative model.`;
});

const cardItem = (item: ModelPicksItem) => ({
  ...item,
  coverImage:
    item.coverImage ??
    item.coverImage_extraLarge ??
    item.coverImage_large ??
    item.coverImage_medium ??
    item.image ??
    undefined,
  averageScore: undefined,
  format: item.format ?? undefined,
  seasonYear: item.seasonYear ?? undefined,
  description: item.description ?? undefined,
});

const maxPerFranchise = 3;

// Cap same-franchise entries at 3 in the preview row by sinking overflow to the
// back; if there's no overflow we still return the natural order.
const visibleRepresentatives = (cluster: ClusterSummary) => {
  const counts = new Map<string | number, number>();
  const primary: ModelPicksItem[] = [];
  const overflow: ModelPicksItem[] = [];
  for (const item of cluster.representative) {
    const key = item.franchise?.id;
    if (key === undefined || key === null) {
      primary.push(item);
      continue;
    }
    const n = counts.get(key) ?? 0;
    if (n < maxPerFranchise) {
      counts.set(key, n + 1);
      primary.push(item);
    } else {
      overflow.push(item);
    }
  }
  const ordered = overflow.length === 0 ? primary : primary.concat(overflow);
  return ordered.slice(0, 8);
};

const fetchClusters = async () => {
  loading.value = true;
  error.value = '';
  try {
    const response = await getClusters(includeAdult.value, 12);
    clusters.value = response.success ? response.data.clusters : [];
  } catch (e) {
    clusters.value = [];
    error.value = e instanceof Error ? e.message : 'Failed to load shelves';
  } finally {
    loading.value = false;
  }
};

onMounted(fetchClusters);
watch(includeAdult, fetchClusters);
</script>

<style scoped>
.shelves-page {
  background: rgb(var(--v-theme-background));
  min-height: 100vh;
}

.shelves-content {
  max-width: 1320px;
  padding: 28px 18px 48px;
}

.shelves-header {
  align-items: flex-start;
  display: flex;
  gap: 16px;
  justify-content: space-between;
  margin-bottom: 18px;
}

.section-kicker {
  color: rgba(var(--v-theme-on-surface), 0.55);
  font-size: 0.75rem;
  font-weight: 700;
  letter-spacing: 0;
  text-transform: uppercase;
}

.adult-setting-chip {
  flex-shrink: 0;
  width: fit-content;
}

.header-status-row {
  align-items: center;
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.state-block {
  align-items: center;
  background: rgb(var(--v-theme-surface));
  border: 1px solid rgba(var(--v-border-color), var(--v-border-opacity));
  border-radius: 8px;
  display: flex;
  flex-direction: column;
  justify-content: center;
  min-height: 220px;
  padding: 28px;
  text-align: center;
}

.shelf-list {
  display: grid;
  gap: 16px;
}

.shelf-section {
  background: rgb(var(--v-theme-surface));
  border: 1px solid rgba(var(--v-border-color), var(--v-border-opacity));
  border-radius: 8px;
  color: inherit;
  overflow: hidden;
  padding: 16px 18px 18px;
  position: relative;
  transition:
    border-color 160ms ease,
    box-shadow 160ms ease;
}

.shelf-section::before {
  background: linear-gradient(
    90deg,
    rgba(var(--v-theme-primary), 0.55),
    rgba(var(--v-theme-primary), 0.25),
    rgba(var(--v-theme-primary), 0.08)
  );
  border-radius: 8px 8px 0 0;
  content: '';
  height: 3px;
  inset: 0 0 auto;
  position: absolute;
}

.shelf-section:hover {
  border-color: rgba(var(--v-theme-primary), 0.28);
  box-shadow: 0 8px 24px rgba(var(--v-theme-on-surface), 0.08);
}

.shelf-section__header {
  align-items: flex-start;
  display: flex;
  gap: 16px;
  justify-content: space-between;
  margin-bottom: 14px;
}

.shelf-count {
  color: rgba(var(--v-theme-on-surface), 0.55);
  font-size: 0.86rem;
}

.shelf-open-link {
  align-items: center;
  color: rgb(var(--v-theme-primary));
  display: inline-flex;
  font-size: 0.82rem;
  font-weight: 700;
  gap: 2px;
  min-height: 32px;
  text-decoration: none;
  white-space: nowrap;
}

.shelf-row__chevron {
  transition:
    color 160ms ease,
    transform 160ms ease;
}

.shelf-open-link:hover .shelf-row__chevron {
  transform: translateX(2px);
}

.shelf-row__cards {
  display: flex;
  flex-wrap: nowrap;
  gap: 10px;
  overflow: visible;
}

.shelf-card {
  flex: 0 0 132px;
  min-width: 0;
  width: 132px;
}

.shelf-card :deep(.anime-card__title) {
  font-size: 0.76rem;
  line-height: 1.25;
  padding: 6px 6px 4px;
  word-break: normal;
  overflow-wrap: normal;
}

.shelf-card :deep(.anime-card__metadata),
.shelf-card :deep(.v-card-text) {
  font-size: 0.68rem !important;
  padding-left: 6px !important;
  padding-right: 6px !important;
}

.shelf-card :deep(.anime-card__metadata),
.shelf-card :deep(.v-card-text div),
.shelf-card :deep(.anime-card__title) {
  min-width: 0;
  overflow: hidden;
}

.shelf-card :deep(.v-card-text .d-flex > div:first-child) {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.shelf-card :deep(.anime-card) {
  border-color: rgba(var(--v-border-color), var(--v-border-opacity)) !important;
  box-shadow: 0 1px 3px rgba(var(--v-theme-on-surface), 0.14) !important;
  transition: none !important;
}

.shelf-card :deep(.anime-card:hover) {
  border-color: rgba(var(--v-border-color), var(--v-border-opacity)) !important;
  box-shadow: 0 1px 3px rgba(var(--v-theme-on-surface), 0.14) !important;
}

.shelf-card :deep(.anime-card),
.shelf-card :deep(.anime-card-link),
.shelf-card :deep(.anime-card__image .v-img__img),
.shelf-card :deep(.anime-card__description-overlay),
.shelf-card :deep(.anime-card__overlay-left) {
  transition: none !important;
}

.shelf-card :deep(.anime-card__image .v-img__img),
.shelf-card :deep(.anime-card:hover .anime-card__image .v-img__img),
.shelf-card :deep(.anime-card.touch-active .anime-card__image .v-img__img) {
  filter: none !important;
  transform: none !important;
}

.shelf-card :deep(.anime-card:hover .anime-card__description-overlay),
.shelf-card :deep(.anime-card.touch-active .anime-card__description-overlay) {
  opacity: 0 !important;
  pointer-events: none !important;
}

.shelf-card :deep(.anime-card:hover .anime-card__overlay-left),
.shelf-card :deep(.anime-card.touch-active .anime-card__overlay-left) {
  opacity: 1 !important;
}

.shelf-card :deep(.anime-card:hover),
.shelf-card :deep(.anime-card.touch-active) {
  transform: none !important;
}

.shelf-row__empty {
  align-items: center;
  background: rgba(var(--v-theme-warning), 0.06);
  border: 1px dashed rgba(var(--v-theme-warning), 0.34);
  border-radius: 8px;
  color: rgba(var(--v-theme-on-surface), 0.65);
  display: flex;
  gap: 10px;
  justify-content: center;
  min-height: 124px;
  padding: 16px;
  text-align: center;
}

.shelf-row__empty-inner {
  align-items: center;
  display: inline-flex;
  flex-direction: column;
  gap: 6px;
  justify-content: center;
}

.shelf-row__empty-icon {
  flex-shrink: 0;
}

.shelf-row__empty-copy {
  text-align: center;
}

.shelf-row__empty-title {
  font-size: 0.88rem;
  font-weight: 600;
}

.settings-link {
  color: rgb(var(--v-theme-warning));
  display: inline-block;
  font-size: 0.78rem;
  font-weight: 600;
  margin-top: 4px;
  text-decoration: none;
}

.settings-link:hover {
  text-decoration: underline;
}

@media (max-width: 760px) {
  .shelves-header {
    flex-direction: column;
  }

  .shelf-section__header {
    align-items: flex-start;
    flex-direction: column;
  }

  .shelf-row__cards {
    gap: 8px;
  }
}
</style>
