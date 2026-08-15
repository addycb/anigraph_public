<template>
  <v-app>
    <AppBar />

    <v-main>
      <v-container fluid>
        <!-- Page Header -->
        <ViewToolbar v-model:card-size="cardSize">
          <template #left>
            <div class="page-title-section">
              <div class="d-flex align-center">
                <v-icon color="primary" size="28" class="mr-2">mdi-lightbulb</v-icon>
                <h1 class="text-h5 font-weight-bold mb-0">Recommended For You</h1>
              </div>
              <p v-if="favoritesCount > 0" class="text-caption text-medium-emphasis ml-9 mb-0">
                Based on {{ favoritesCount }} favorites
              </p>
            </div>
          </template>
        </ViewToolbar>

        <v-alert
          v-if="isAuthenticated && refreshState.isVisible"
          :type="refreshState.type"
          variant="tonal"
          class="mb-6"
        >
          {{ refreshState.message }}
          <template v-if="refreshState.showRetry" #append>
            <v-btn color="primary" variant="text" :loading="computing" @click="computeRecommendations"> Retry </v-btn>
          </template>
        </v-alert>

        <!-- Loading State -->
        <v-row v-if="authLoading || loading">
          <v-col cols="12" class="text-center py-12">
            <v-progress-circular indeterminate color="primary" size="64" />
            <p class="text-h6 mt-4">Loading recommendations...</p>
          </v-col>
        </v-row>

        <!-- Results Grid -->
        <v-row v-else-if="recommendationsList.length > 0">
          <v-col v-for="anime in recommendationsList" :key="anime.id" cols="12" sm="6" md="4" :lg="cardColSize">
            <AnimeCard :anime="anime" />
          </v-col>
        </v-row>

        <!-- Not Logged In State -->
        <v-row v-else-if="!isAuthenticated">
          <v-col cols="12" class="text-center py-12">
            <v-icon size="80" color="grey">mdi-account-lock</v-icon>
            <h2 class="text-h4 mt-4">Login Required</h2>
            <p class="text-h6 text-medium-emphasis mt-2">
              Please log in with Google to get personalized recommendations
            </p>
            <AuthButton class="mt-4" />
          </v-col>
        </v-row>

        <!-- Empty State - Not Enough Favorites -->
        <v-row v-else-if="favoritesCount < 3">
          <v-col cols="12" class="text-center py-12">
            <v-icon size="80" color="grey">mdi-heart-outline</v-icon>
            <h2 class="text-h4 mt-4">Favorite more anime to get recommendations</h2>
            <p class="text-h6 text-medium-emphasis mt-2">You need at least 3 favorites ({{ favoritesCount }}/3)</p>
            <v-btn color="primary" size="large" class="mt-4" to="/favorites">
              <v-icon start>mdi-heart</v-icon>
              Go to Favorites
            </v-btn>
          </v-col>
        </v-row>

        <!-- Pending Refresh State -->
        <v-row v-else-if="recommendationStatus === 'pending'">
          <v-col cols="12" class="text-center py-12">
            <v-icon size="80" color="primary">mdi-auto-fix</v-icon>
            <h2 class="text-h4 mt-4">Preparing Your Recommendations</h2>
            <p class="text-h6 text-medium-emphasis mt-2">
              Building personalized anime recommendations based on your {{ favoritesCount }} favorites
            </p>
            <v-progress-circular indeterminate color="primary" size="40" class="mt-4" />
          </v-col>
        </v-row>

        <!-- Failed Refresh State -->
        <v-row v-else-if="recommendationStatus === 'failed'">
          <v-col cols="12" class="text-center py-12">
            <v-icon size="80" color="error">mdi-alert-circle-outline</v-icon>
            <h2 class="text-h4 mt-4">Couldn’t Refresh Recommendations</h2>
            <p class="text-h6 text-medium-emphasis mt-2">Please try again in a moment</p>
            <v-btn color="primary" size="large" class="mt-4" :loading="computing" @click="computeRecommendations">
              <v-icon start>mdi-refresh</v-icon>
              Retry Refresh
            </v-btn>
          </v-col>
        </v-row>

        <!-- Empty State - No Results -->
        <v-row v-else>
          <v-col cols="12" class="text-center py-12">
            <v-icon size="64" color="grey">mdi-archive-outline</v-icon>
            <p class="text-h6 mt-4">No recommendations available</p>
            <p class="text-body-1 text-medium-emphasis">Try favoriting more anime to improve recommendations</p>
          </v-col>
        </v-row>

        <!-- Infinite Scroll Sentinel -->
        <div ref="sentinel" class="scroll-sentinel">
          <v-progress-circular v-if="loadingMore" indeterminate color="primary" size="40" />
          <p v-else-if="!loading && !hasMore && recommendationsList.length > 0" class="scroll-sentinel__end">
            That&apos;s all your matches. Favorite more anime to expand them.
          </p>
        </div>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { useCardSize } from '~/composables/useCardSize';
import { useAuth } from '~/composables/useAuth';
import { useCsrf } from '~/composables/useCsrf';
import { useJobStream } from '~/composables/useJobStream';
import { useSettings } from '~/composables/useSettings';
import { api, type ApiResponse } from '~/utils/api';
import type { AnimeSummary } from '~/types/entities';

const { cardSize, cardColSize } = useCardSize();
const { isAuthenticated, loading: authLoading, whenAuthResolved } = useAuth();
const { csrfPost } = useCsrf();
const { includeAdult } = useSettings();

const loading = ref(true);
const loadingMore = ref(false);
type RecommendationItem = {
  id: number;
} & AnimeSummary;

interface RecommendationResponse extends ApiResponse<RecommendationItem[] | undefined> {
  favoritesCount?: number;
  status?: 'ready' | 'pending' | 'stale' | 'failed';
  isRefreshing?: boolean;
  message?: string;
}

type RefreshRequestResponse = {
  status?: 'ready' | 'pending' | 'stale' | 'failed';
  isRefreshing?: boolean;
  message?: string;
};

const recommendationsList = ref<RecommendationItem[]>([]);
const hasMore = ref(true);
const offset = ref(0);
const limit = 24;
const favoritesCount = ref(0);
const computing = ref(false);
const recommendationStatus = ref<'ready' | 'pending' | 'stale' | 'failed'>('ready');
const isRefreshing = ref(false);
const statusMessage = ref('');

const sentinel = ref<HTMLElement | null>(null);
let observer: IntersectionObserver | null = null;
// Latest sentinel visibility (same pattern as welcome.vue): IntersectionObserver
// reports transitions only, so an append that leaves the sentinel inside the
// rootMargin zone produces no new callback. fetchRecommendations re-checks this
// flag after each fetch and keeps loading until the sentinel leaves the zone.
let sentinelInZone = false;

const maybeLoadMore = () => {
  if (loading.value || loadingMore.value || !hasMore.value) return;
  if (recommendationsList.value.length === 0) return;
  loadMore();
};

// SSE stream replaces the old 4-second polling loop.
const { jobStatus: recsJobStatus } = useJobStream('recommendations');
const { jobStatus: tasteJobStatus } = useJobStream('taste_profile');

// When either background job reports a new status, update local state.
watch([recsJobStatus, tasteJobStatus], () => {
  const s = recsJobStatus.value;
  if (!s) return;

  if (s === 'ready') {
    // Job just finished -- refetch data to show new results.
    recommendationStatus.value = 'ready';
    isRefreshing.value = false;
    statusMessage.value = '';
    fetchRecommendations(false, true);
  } else if (s === 'failed') {
    recommendationStatus.value = 'failed';
    isRefreshing.value = false;
  } else if (s === 'pending' || s === 'running') {
    isRefreshing.value = true;
    if (recommendationStatus.value === 'ready' && recommendationsList.value.length > 0) {
      recommendationStatus.value = 'stale';
    } else if (recommendationsList.value.length === 0) {
      recommendationStatus.value = 'pending';
    }
  }
});

const refreshState = computed(() => {
  if (recommendationStatus.value === 'stale' && isRefreshing.value) {
    return {
      isVisible: true,
      type: 'info' as const,
      message:
        statusMessage.value || 'Refreshing recommendations in the background. New results will appear automatically.',
      showRetry: false,
    };
  }

  if (recommendationStatus.value === 'pending') {
    return {
      isVisible: true,
      type: 'info' as const,
      message: statusMessage.value || 'Building your first recommendation set. This page will update automatically.',
      showRetry: false,
    };
  }

  if (recommendationStatus.value === 'failed') {
    return {
      isVisible: true,
      type: 'warning' as const,
      message: statusMessage.value || 'Unable to refresh recommendations right now.',
      showRetry: recommendationsList.value.length === 0,
    };
  }

  return {
    isVisible: false,
    type: 'info' as const,
    message: '',
    showRetry: false,
  };
});

const fetchRecommendations = async (append = false, silent = false) => {
  if (!isAuthenticated.value) {
    loading.value = false;
    return;
  }
  if (append) {
    loadingMore.value = true;
  } else if (!silent) {
    loading.value = true;
    offset.value = 0;
    recommendationsList.value = [];
  }

  try {
    // A silent refresh replaces the whole list, so it must re-fetch everything
    // the user has paged through — fetching only the current offset's page
    // would shrink the list to a single mid-offset slice.
    const fetchLimit = !append && silent ? Math.max(limit, recommendationsList.value.length) : limit;
    const fetchOffset = !append && silent ? 0 : offset.value;
    const params: Record<string, number | string> = {
      limit: fetchLimit,
      offset: fetchOffset,
      includeAdult: String(includeAdult.value),
    };

    const response = await api<RecommendationResponse>('/user/recommendations', { params });

    // Update favorites count from response (avoids separate API call)
    if (response.favoritesCount !== undefined) {
      favoritesCount.value = response.favoritesCount;
    }
    recommendationStatus.value = response.status || 'ready';
    isRefreshing.value = !!response.isRefreshing;
    statusMessage.value = response.message || '';

    if (response.success && response.data) {
      if (append) {
        // Offset pagination isn't stable: a background recompute can rewrite
        // the predictions between pages, so later pages may repeat items.
        const existing = new Set(recommendationsList.value.map(a => a.id));
        const fresh = response.data.filter(a => !existing.has(a.id));
        recommendationsList.value = [...recommendationsList.value, ...fresh];
      } else {
        recommendationsList.value = response.data;
        // Keep the paging cursor in sync with what's actually displayed so the
        // next Load More continues after the refreshed window.
        offset.value = Math.max(0, response.data.length - limit);
      }

      hasMore.value = response.data.length >= fetchLimit;
    } else if (!append) {
      recommendationsList.value = [];
      hasMore.value = false;
    }
  } catch (error) {
    console.error('Error fetching recommendations:', error);
  } finally {
    loading.value = false;
    loadingMore.value = false;
  }
  // A page append may not push the sentinel out of the observer's zone (no new
  // transition, no callback) — keep fetching until it actually leaves.
  if (sentinelInZone) maybeLoadMore();
};

const computeRecommendations = async () => {
  computing.value = true;
  try {
    const response = await csrfPost<RefreshRequestResponse>('/api/user/compute-recommendations');
    recommendationStatus.value = response.status || 'pending';
    isRefreshing.value = !!response.isRefreshing;
    statusMessage.value = response.message || 'Refreshing recommendations in the background.';
    await fetchRecommendations(false, true);
  } catch (error) {
    console.error('Error computing recommendations:', error);
    statusMessage.value =
      error instanceof Error ? error.message : 'Failed to compute recommendations. Please try again.';
    recommendationStatus.value = 'failed';
    isRefreshing.value = false;
  } finally {
    computing.value = false;
  }
};

const loadMore = () => {
  offset.value += limit;
  fetchRecommendations(true);
};

// Load recommendations once auth resolves. Waiting on whenAuthResolved (rather
// than watching isAuthenticated) matters for logged-out cold loads: the flag
// never transitions false -> false, so a watcher would leave loading stuck true.
onMounted(async () => {
  if (sentinel.value) {
    observer = new IntersectionObserver(
      entries => {
        // Coalesced entries arrive oldest-first; the last one is current truth.
        sentinelInZone = entries[entries.length - 1].isIntersecting;
        if (sentinelInZone) maybeLoadMore();
      },
      { rootMargin: '600px' },
    );
    observer.observe(sentinel.value);
  }

  await whenAuthResolved();
  if (isAuthenticated.value) {
    fetchRecommendations();
  } else {
    loading.value = false;
  }
});

onBeforeUnmount(() => {
  observer?.disconnect();
});

// Handle login/logout while the page is open.
watch(isAuthenticated, authenticated => {
  if (authLoading.value) return;
  if (authenticated) {
    fetchRecommendations();
  } else {
    recommendationsList.value = [];
    loading.value = false;
  }
});
</script>

<style scoped>
.scroll-sentinel {
  display: flex;
  justify-content: center;
  align-items: center;
  min-height: 60px;
  margin-top: 8px;
}

.scroll-sentinel__end {
  color: var(--color-text-muted);
  font-size: 0.9rem;
}
</style>
