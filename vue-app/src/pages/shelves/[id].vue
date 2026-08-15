<template>
  <v-app>
    <AppBar clickable-title />

    <v-main class="shelf-page">
      <v-container fluid class="shelf-content">
        <div class="shelf-header">
          <div>
            <v-btn to="/shelves" variant="text" color="primary" class="mb-2 px-0">
              <v-icon start size="18">mdi-arrow-left</v-icon>
              Shelves
            </v-btn>
            <p class="section-kicker mb-2">Collaborative shelf</p>
            <h1 class="text-h4 font-weight-bold mb-2">Shelf {{ clusterId }}</h1>
            <p class="text-body-2 text-medium-emphasis mb-0">
              {{
                detail ? `${detail.size} titles in this shelf.` : 'Titles grouped by the current collaborative model.'
              }}
            </p>
          </div>
        </div>

        <v-chip
          v-if="!includeAdult"
          to="/settings?highlight=adult"
          size="small"
          color="warning"
          variant="tonal"
          prepend-icon="mdi-eye-off-outline"
          class="adult-setting-chip mb-4"
        >
          Adult content hidden
        </v-chip>

        <div v-if="loading" class="state-block">
          <v-progress-circular indeterminate color="primary" size="44" />
          <p class="text-body-2 mt-3">Loading shelf...</p>
        </div>

        <div v-else-if="error" class="state-block">
          <v-icon size="44" color="error">mdi-alert-circle</v-icon>
          <p class="text-body-1 mt-3">{{ error }}</p>
          <v-btn color="primary" variant="tonal" class="mt-2" @click="fetchCluster"> Try Again </v-btn>
        </div>

        <template v-else-if="detail">
          <section class="shelf-section">
            <div class="section-heading">
              <div>
                <p class="section-kicker mb-1">From this shelf</p>
                <h2 class="text-h5 mb-0">Shelf {{ detail.id }} titles</h2>
              </div>
            </div>

            <v-row>
              <v-col v-for="item in visibleShelfItems" :key="item.anilistId" cols="6" sm="4" md="3" lg="2">
                <AnimeCard :anime="cardItem(item)" reserve-metadata-space />
              </v-col>
            </v-row>

            <div v-if="!showAllShelfItems && canShowMore" class="show-more-wrap">
              <v-btn variant="tonal" color="primary" @click="expandAllShelfItems">
                Show all {{ detail.size }} titles
              </v-btn>
            </div>
            <div v-else-if="showAllShelfItems" ref="sentinel" class="show-more-wrap">
              <v-progress-circular v-if="loadingMore" indeterminate color="primary" size="36" />
              <v-btn
                v-else-if="detail.items.length > collapsedShelfItemCount"
                variant="text"
                color="primary"
                @click="collapseShelfItems"
              >
                Show fewer titles
              </v-btn>
            </div>
          </section>

          <section v-if="detail.bridges.length > 0" class="shelf-section">
            <div class="section-heading">
              <div>
                <p class="section-kicker mb-1">Nearby shelves</p>
                <h2 class="text-h5 mb-0">Bridge titles</h2>
              </div>
            </div>

            <v-row class="bridge-grid">
              <v-col
                v-for="item in detail.bridges"
                :key="`bridge-${item.anilistId}`"
                cols="6"
                sm="4"
                md="3"
                lg="2"
                class="bridge-col"
              >
                <div class="bridge-card">
                  <AnimeCard :anime="cardItem(item)" reserve-metadata-space />
                  <RouterLink
                    v-if="item.clusterId !== undefined && item.clusterId !== detail.id"
                    :to="`/shelves/${item.clusterId}`"
                    class="bridge-shelf-link"
                  >
                    <v-icon size="14">mdi-view-grid-outline</v-icon>
                    Shelf {{ item.clusterId }}
                  </RouterLink>
                </div>
              </v-col>
            </v-row>
          </section>
        </template>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { RouterLink, useRoute } from 'vue-router';
import AnimeCard from '@/components/AnimeCard.vue';
import { getClusterDetail } from '@/utils/api-anime';
import { useSettings } from '@/composables/useSettings';
import type { ClusterDetailData, ModelPicksItem } from '@/types/api';

const route = useRoute();
const { includeAdult } = useSettings();

const loading = ref(false);
const loadingMore = ref(false);
const error = ref('');
const detail = ref<ClusterDetailData | null>(null);
const showAllShelfItems = ref(false);
const hasMore = ref(false);
const sentinel = ref<HTMLElement | null>(null);
let observer: IntersectionObserver | null = null;
const collapsedShelfItemCount = 18;
const pageSize = 30;

const clusterId = computed(() => String(route.params.id ?? ''));
const maxPerFranchise = 3;

const canShowMore = computed(() => {
  if (!detail.value) return false;
  return detail.value.items.length > collapsedShelfItemCount || hasMore.value;
});

const orderedShelfItems = computed(() => {
  if (!detail.value) return [];
  const counts = new Map<string | number, number>();
  const primary: ModelPicksItem[] = [];
  const overflow: ModelPicksItem[] = [];
  for (const item of detail.value.items) {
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
  return overflow.length === 0 ? primary : primary.concat(overflow);
});

const visibleShelfItems = computed(() => {
  const items = orderedShelfItems.value;
  return showAllShelfItems.value ? items : items.slice(0, collapsedShelfItemCount);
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
  averageScore: item.averageScore ?? undefined,
  format: item.format ?? undefined,
  seasonYear: item.seasonYear ?? undefined,
  description: item.description ?? undefined,
});

const disconnectObserver = () => {
  if (observer) {
    observer.disconnect();
    observer = null;
  }
};

const loadMore = async () => {
  if (loadingMore.value || !hasMore.value || !detail.value || !clusterId.value) return;
  loadingMore.value = true;
  try {
    const offset = detail.value.items.length;
    const response = await getClusterDetail(clusterId.value, includeAdult.value, pageSize, 0, offset);
    if (response.success && response.data.items.length > 0) {
      detail.value = {
        ...detail.value,
        items: detail.value.items.concat(response.data.items),
      };
    }
    const total = detail.value.size;
    hasMore.value = detail.value.items.length < total && response.success && response.data.items.length > 0;
  } finally {
    loadingMore.value = false;
  }
};

const ensureObserver = async () => {
  await nextTick();
  disconnectObserver();
  if (!sentinel.value) return;
  observer = new IntersectionObserver(
    ([entry]) => {
      if (entry.isIntersecting && hasMore.value && !loadingMore.value) {
        loadMore();
      }
    },
    { rootMargin: '400px' },
  );
  observer.observe(sentinel.value);
};

const expandAllShelfItems = () => {
  showAllShelfItems.value = true;
  if (hasMore.value) {
    ensureObserver();
  }
};

const collapseShelfItems = () => {
  showAllShelfItems.value = false;
  disconnectObserver();
};

const fetchCluster = async () => {
  if (!clusterId.value) return;
  loading.value = true;
  error.value = '';
  disconnectObserver();
  try {
    const response = await getClusterDetail(clusterId.value, includeAdult.value, pageSize, 30, 0);
    if (response.success) {
      detail.value = response.data;
      showAllShelfItems.value = false;
      hasMore.value = response.data.items.length < response.data.size && response.data.items.length > 0;
      document.title = `Shelf ${response.data.id} - Anigraph`;
    } else {
      detail.value = null;
      hasMore.value = false;
      error.value = 'Shelf not found';
    }
  } catch (e) {
    detail.value = null;
    hasMore.value = false;
    error.value = e instanceof Error ? e.message : 'Failed to load shelf';
  } finally {
    loading.value = false;
  }
};

onMounted(fetchCluster);
onBeforeUnmount(disconnectObserver);
watch([clusterId, includeAdult], fetchCluster);
</script>

<style scoped>
.shelf-page {
  background: rgb(var(--v-theme-background));
  min-height: 100vh;
}

.shelf-content {
  max-width: 1320px;
  padding: 28px 18px 52px;
}

.shelf-header,
.section-heading {
  align-items: flex-start;
  display: flex;
  gap: 16px;
  justify-content: space-between;
}

.shelf-header {
  margin-bottom: 22px;
}

.section-heading {
  margin-bottom: 16px;
}

.section-kicker {
  color: rgba(var(--v-theme-on-surface), 0.55);
  font-size: 0.75rem;
  font-weight: 700;
  letter-spacing: 0;
  text-transform: uppercase;
}

.adult-setting-chip {
  width: fit-content;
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

.shelf-section {
  background: rgb(var(--v-theme-surface));
  border: 1px solid rgba(var(--v-border-color), var(--v-border-opacity));
  border-radius: 8px;
  margin-bottom: 18px;
  padding: 18px;
}

.bridge-shelf-link {
  align-items: center;
  background: rgba(var(--v-theme-primary), 0.08);
  border: 1px solid rgba(var(--v-theme-primary), 0.18);
  border-radius: 6px;
  color: rgb(var(--v-theme-primary));
  display: flex;
  font-size: 0.78rem;
  font-weight: 700;
  gap: 4px;
  justify-content: center;
  margin-top: 10px;
  min-height: 28px;
  padding: 4px 8px;
  text-decoration: none;
  width: 100%;
}

.bridge-shelf-link:hover {
  background: rgba(var(--v-theme-primary), 0.12);
}

.bridge-card {
  display: flex;
  flex-direction: column;
  height: 100%;
}

.bridge-grid {
  row-gap: 12px;
}

.bridge-col {
  padding-bottom: 18px;
}

.show-more-wrap {
  display: flex;
  justify-content: center;
  margin-top: 18px;
}

@media (max-width: 760px) {
  .shelf-header,
  .section-heading {
    flex-direction: column;
  }
}
</style>
