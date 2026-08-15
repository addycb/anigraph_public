<template>
  <div class="welcome">
    <header class="welcome__header">
      <div class="welcome__intro">
        <h1 class="welcome__title">Build your For You</h1>
        <p class="welcome__subtitle">
          Heart a few anime you love. We&apos;ll learn your taste and personalize the whole app.
        </p>
      </div>

      <button class="welcome__skip" @click="goHome">Skip for now</button>

      <QuickAddSearch class="welcome__search" />
    </header>

    <div class="welcome__progress" :class="{ 'welcome__progress--done': unlocked }">
      <template v-if="!unlocked">
        <div class="welcome__progress-bar">
          <div class="welcome__progress-fill" :style="{ width: progressPct + '%' }"></div>
        </div>
        <span class="welcome__progress-label">
          {{ progressLabel }}
        </span>
      </template>
      <template v-else>
        <span class="welcome__unlocked">🎉 Personalization unlocked — keep adding, or head to your home.</span>
        <v-btn color="primary" size="small" class="welcome__cta" @click="goHome">
          See your home
          <v-icon end>mdi-arrow-right</v-icon>
        </v-btn>
      </template>
    </div>

    <!-- Same responsive column grid as the home page so cards match the size and
         breakpoints users see everywhere else (shares the stored card-size pref). -->
    <main>
      <v-row>
        <v-col v-for="anime in items" :key="anime.anilistId" cols="12" sm="6" md="4" :lg="cardColSize">
          <AnimeCard :anime="anime" heart-overlay hide-list-button />
        </v-col>
      </v-row>
    </main>

    <div ref="sentinel" class="welcome__sentinel">
      <v-progress-circular v-if="loading" indeterminate color="primary" size="28" />
      <p v-else-if="done && items.length" class="welcome__end">You&apos;re all caught up.</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue';
import { useRouter } from 'vue-router';
import { api, type ApiResponse } from '@/utils/api';
import { useAuth } from '@/composables/useAuth';
import { useCardSize } from '@/composables/useCardSize';
import { useFavorites } from '@/composables/useFavorites';
import { usePersonalization } from '@/composables/usePersonalization';
import { useSettings } from '@/composables/useSettings';
import AnimeCard from '@/components/AnimeCard.vue';
import QuickAddSearch from '@/components/QuickAddSearch.vue';
import type { AnimeSummary } from '@/types/entities';

// Favorites needed to cross the personalization gate (MinFavoritesForReranker).
const TARGET = 3;
const PAGE_SIZE = 12;

interface FeedResponse extends ApiResponse<AnimeSummary[]> {
  eligible: boolean;
  favoritesCount: number;
}

const router = useRouter();
const { cardColSize } = useCardSize();
const { isAuthenticated, whenAuthResolved } = useAuth();
const { fetchFavorites, favoritedAnimeIds } = useFavorites();
const { includeAdult } = useSettings();

const items = ref<AnimeSummary[]>([]);
const seen = new Set<number>();
const loading = ref(false);
const done = ref(false);
// Shared session cache: seeding it here means the home page (and its "For You"
// default) gets an instant answer right after onboarding, no extra round trip.
const { eligible: serverEligible, fetchEligibility, seed } = usePersonalization();
const sentinel = ref<HTMLElement | null>(null);
// Per-mount nonce: the feed path is client-cacheable by URL, but the feed is
// user-specific and adapts as favorites are added, so bust the cache per visit.
const nonce = Date.now();

// Live favorite count drives the progress UI immediately when the card heart is
// tapped (the AnimeCard mutates the shared favorites cache).
const favCount = computed(() => favoritedAnimeIds.value.size);
// "Unlocked" is server truth only: eligibility needs >= TARGET favorites the CF
// model knows about, so a local count of 3 obscure titles must not celebrate a
// gate that /home won't actually open. Sticky once true: every favorite change
// invalidates the shared eligibility cache (null while re-fetching), and the
// banner must not flicker back to the progress bar during that window.
const unlocked = ref(false);
watch(
  serverEligible,
  v => {
    if (v === true) unlocked.value = true;
  },
  { immediate: true },
);
const remaining = computed(() => Math.max(0, TARGET - favCount.value));
const progressPct = computed(() => Math.min(100, (favCount.value / TARGET) * 100));

const checkingEligibility = ref(false);
const progressLabel = computed(() => {
  if (remaining.value > 0) return `${remaining.value} more to unlock your personalized feed`;
  if (checkingEligibility.value) return 'Checking your favorites…';
  return 'Almost there! Add another well-known title or two';
});

// Re-check server eligibility once the local count crosses the target. Small
// delay lets the optimistic heart's POST land server-side before we ask.
// Force-refresh: the session cache may still hold the pre-gate answer.
const recheckEligibility = async () => {
  if (checkingEligibility.value || serverEligible.value) return;
  checkingEligibility.value = true;
  try {
    await new Promise(r => setTimeout(r, 800));
    await fetchEligibility(true);
  } catch {
    // keep locked; the next feed page fetch also refreshes eligibility
  } finally {
    checkingEligibility.value = false;
  }
};
watch(favCount, n => {
  if (n >= TARGET && !serverEligible.value) recheckEligibility();
});

let observer: IntersectionObserver | null = null;
// Latest sentinel visibility. IntersectionObserver reports transitions only:
// a 12-card page (~2 grid rows) is shorter than the 600px rootMargin, so an
// append can leave the sentinel inside the zone — no new transition, no new
// callback, scroll stalls. fetchPage re-checks this flag after appending and
// keeps fetching until the sentinel actually leaves the zone.
let sentinelInZone = false;

const fetchPage = async () => {
  if (loading.value || done.value) return;
  loading.value = true;
  try {
    const res = await api<FeedResponse>('/anime/for-you-feed', {
      params: {
        limit: PAGE_SIZE,
        includeAdult: String(includeAdult.value),
        exclude: Array.from(seen).map(String),
        _: nonce,
      },
    });
    seed(res.eligible);
    const fresh = (res.data || []).filter(a => {
      const id = Number(a.anilistId);
      if (seen.has(id)) return false;
      seen.add(id);
      return true;
    });
    if (fresh.length === 0) {
      done.value = true;
    } else {
      items.value = items.value.concat(fresh);
    }
  } catch (e) {
    console.error('for-you feed failed', e);
    done.value = true;
  } finally {
    loading.value = false;
  }
  if (sentinelInZone && !done.value) void fetchPage();
};

const goHome = () => {
  router.push('/home');
};

onMounted(async () => {
  // Onboarding is for signed-in users. Auth resolves asynchronously on app boot
  // (useAuth starts loading=true), so on a cold load of /welcome we must WAIT
  // for it — checking a still-loading state once would skip the login bounce
  // for anon visitors and fetch zero favorites for signed-in ones (fetchLists
  // no-ops while auth is unresolved, leaving the progress bar and hearts dead).
  await whenAuthResolved();
  if (!isAuthenticated.value) {
    router.replace({ path: '/login', query: { redirect: '/welcome' } });
    return;
  }
  await fetchFavorites();
  await fetchPage();

  if (sentinel.value) {
    observer = new IntersectionObserver(
      entries => {
        // Coalesced entries arrive oldest-first; the last one is current truth.
        sentinelInZone = entries[entries.length - 1].isIntersecting;
        if (sentinelInZone) fetchPage();
      },
      { rootMargin: '600px' },
    );
    observer.observe(sentinel.value);
  }
});

onBeforeUnmount(() => {
  observer?.disconnect();
});
</script>

<style scoped>
/* Full-width like the home grid; cards get their size from the shared column
   breakpoints rather than a page max-width. */
.welcome {
  padding: 24px 24px 80px;
}

/* Intro scrolls away with the page; only the slim progress strip below sticks. */
.welcome__header {
  position: relative;
  padding: 16px 0 0;
}

.welcome__search {
  margin-top: 14px;
}

.welcome__title {
  font-size: 1.6rem;
  font-weight: 700;
  margin: 0;
  color: var(--color-text);
}

.welcome__subtitle {
  margin: 4px 0 0;
  color: var(--color-text-muted);
  font-size: 0.95rem;
}

.welcome__progress {
  position: sticky;
  top: 0;
  z-index: 5;
  background: var(--color-bg);
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 0;
  margin: 6px 0 20px;
  border-bottom: 1px solid var(--color-primary-border);
  flex-wrap: wrap;
}

.welcome__progress-bar {
  flex: 1;
  min-width: 140px;
  height: 8px;
  border-radius: 999px;
  background: rgba(var(--color-text-rgb), 0.12);
  overflow: hidden;
}

.welcome__progress-fill {
  height: 100%;
  background: var(--color-primary);
  border-radius: 999px;
  transition: width 0.35s ease;
}

.welcome__progress-label {
  font-size: 0.85rem;
  color: var(--color-text-muted);
  white-space: nowrap;
}

.welcome__unlocked {
  font-size: 0.95rem;
  color: var(--color-text);
  font-weight: 600;
}

.welcome__cta {
  margin-left: auto;
}

.welcome__skip {
  position: absolute;
  top: 16px;
  right: 0;
  background: none;
  border: none;
  color: var(--color-text-muted);
  font-size: 0.85rem;
  cursor: pointer;
  padding: 4px 8px;
}

.welcome__skip:hover {
  color: var(--color-text);
  text-decoration: underline;
}

.welcome__sentinel {
  display: flex;
  justify-content: center;
  align-items: center;
  min-height: 60px;
  margin-top: 24px;
}

.welcome__end {
  color: var(--color-text-muted);
  font-size: 0.9rem;
}
</style>
