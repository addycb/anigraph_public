<template>
  <div>
    <!-- Loading State -->
    <v-row v-if="loading">
      <v-col cols="12" class="text-center py-12">
        <v-progress-circular indeterminate color="primary" size="64" />
        <p class="text-h6 mt-4">Analyzing your taste...</p>
      </v-col>
    </v-row>

    <!-- No Profile Yet -->
    <v-row v-else-if="!profile && profileStatus !== 'pending'">
      <v-col cols="12" class="text-center py-12">
        <v-icon size="80" color="grey">mdi-chart-box-outline</v-icon>
        <h2 class="text-h4 mt-4">Discover your anime DNA</h2>
        <p class="text-h6 text-medium-emphasis mt-2">
          Favorite at least 3 anime to unlock your personalized taste profile.
        </p>
        <v-btn color="primary" size="large" class="mt-4" @click="$emit('start-favoriting')">
          <v-icon start>mdi-heart</v-icon>
          Start favoriting
        </v-btn>
      </v-col>
    </v-row>

    <!-- Pending Profile State -->
    <v-row v-else-if="!profile && profileStatus === 'pending'">
      <v-col cols="12" class="text-center py-12">
        <v-icon size="80" color="primary">mdi-auto-fix</v-icon>
        <h2 class="text-h4 mt-4">Preparing your taste profile</h2>
        <p class="text-h6 text-medium-emphasis mt-2">Building your profile from {{ favoritesCount }} favorites</p>
        <v-progress-circular indeterminate color="primary" size="40" class="mt-4" />
      </v-col>
    </v-row>

    <!-- Profile Display -->
    <template v-else>
      <v-alert v-if="profileAlert.visible" :type="profileAlert.type" variant="tonal" class="mb-6">
        {{ profileAlert.message }}
        <template v-if="profileAlert.showRetry" #append>
          <v-btn color="primary" variant="text" :loading="refreshing" @click="refreshProfile"> Retry </v-btn>
        </template>
      </v-alert>

      <!-- Hero: summary + stats strip -->
      <section class="profile-hero mb-10">
        <p class="hero-summary">{{ profile?.tasteSummary }}</p>

        <div class="stats-strip">
          <div class="stat">
            <div class="stat-value">{{ profile?.totalFavorites }}</div>
            <div class="stat-label">favorites</div>
          </div>
          <v-divider vertical />
          <div v-if="profile?.preferredEra" class="stat">
            <div class="stat-value">{{ profile.preferredEra }}</div>
            <div class="stat-label">favorite era</div>
          </div>
          <v-divider v-if="profile?.preferredGenres?.length" vertical />
          <div v-if="profile?.preferredGenres?.length" class="stat">
            <div class="stat-value">{{ profile.preferredGenres[0] }}</div>
            <div class="stat-label">top genre</div>
          </div>
          <v-divider v-if="profile?.topStudios?.length" vertical />
          <div v-if="profile?.topStudios?.length" class="stat">
            <div class="stat-value">{{ profile.topStudios[0].name }}</div>
            <div class="stat-label">top studio</div>
          </div>
        </div>
      </section>

      <!-- Your Vibe (genres) -->
      <section v-if="profile?.preferredGenres?.length" class="profile-section mb-10">
        <div class="section-header">
          <v-icon color="primary" class="mr-2">mdi-tag-multiple</v-icon>
          <h2 class="section-title">Your vibe</h2>
        </div>
        <div class="chip-row">
          <v-chip v-for="genre in profile?.preferredGenres" :key="genre" color="primary" variant="tonal" size="default">
            {{ genre }}
          </v-chip>
        </div>
      </section>

      <!-- Frequent Studios -->
      <section v-if="profile?.topStudios?.length" class="profile-section mb-10">
        <div class="section-header">
          <v-icon color="primary" class="mr-2">mdi-office-building</v-icon>
          <h2 class="section-title">Frequent studios</h2>
        </div>
        <div class="chip-row">
          <v-chip
            v-for="studio in profile?.topStudios"
            :key="studio.name"
            color="secondary"
            variant="tonal"
            size="default"
            :to="`/studio/${encodeURIComponent(studio.routeName || studio.name)}`"
          >
            {{ studio.name }}
          </v-chip>
        </div>
      </section>

      <!-- Creators You Love -->
      <section v-if="profile?.topStaff?.length" class="profile-section mb-6">
        <div class="section-header">
          <v-icon color="primary" class="mr-2">mdi-account-group</v-icon>
          <h2 class="section-title">Creators you love</h2>
        </div>
        <div class="staff-row">
          <router-link
            v-for="staff in profile?.topStaff"
            :key="staff.id"
            :to="`/staff/${staff.anilist_id}`"
            class="staff-card"
          >
            <v-avatar v-if="staff.image_medium" size="80">
              <v-img :src="staff.image_medium" />
            </v-avatar>
            <v-avatar v-else color="grey-darken-2" size="80">
              <v-icon size="40">mdi-account</v-icon>
            </v-avatar>
            <div class="staff-name">{{ staff.name_en }}</div>
            <div v-if="staff.primary_occupations?.length" class="staff-role">
              {{ staff.primary_occupations[0] }}
            </div>
          </router-link>
        </div>
      </section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import { api } from '@/utils/api';
import { useCsrf } from '@/composables/useCsrf';
import { useJobStream } from '@/composables/useJobStream';

const { csrfPost } = useCsrf();

interface HiddenPattern {
  pattern: string;
  confidence: number;
  evidence: string[];
  insight: string;
  surprise: 'high' | 'medium' | 'low';
}

interface TasteProfileStaff {
  id: number;
  anilist_id: number;
  name_en?: string | null;
  image_medium?: string | null;
  primary_occupations?: string[];
}

interface TasteProfileStudio {
  name: string;
  routeName?: string;
}

interface TasteProfileData {
  tasteSummary: string;
  totalFavorites: number;
  preferredGenres: string[];
  preferredTags: string[];
  preferredEra: string;
  hiddenPatterns: HiddenPattern[];
  topStaff: TasteProfileStaff[];
  topStudios: TasteProfileStudio[];
  lastComputed?: string;
}

interface TasteProfileResponse {
  exists: boolean;
  status?: 'ready' | 'pending' | 'stale' | 'failed';
  isRefreshing?: boolean;
  message?: string;
  favoritesCount?: number;
  profile?: TasteProfileData | null;
}

interface TasteProfileRefreshResponse {
  status?: 'ready' | 'pending' | 'stale' | 'failed';
  isRefreshing?: boolean;
  message?: string;
}

const props = defineProps<{
  profileData?: TasteProfileData | null;
  showTitle?: boolean;
}>();

defineEmits(['start-favoriting']);

const loading = ref(false);
const refreshing = ref(false);
const fetchedProfile = ref<TasteProfileData | null>(null);
const favoritesCount = ref(0);
const profileStatus = ref<'ready' | 'pending' | 'stale' | 'failed'>('ready');
const isRefreshing = ref(false);
const statusMessage = ref('');

const profile = computed(() => props.profileData || fetchedProfile.value);

const { jobStatus: tasteJobStatus } = useJobStream('taste_profile');

watch(tasteJobStatus, s => {
  if (!s) return;

  if (s === 'ready') {
    profileStatus.value = 'ready';
    isRefreshing.value = false;
    statusMessage.value = '';
    void loadProfile(true);
  } else if (s === 'failed') {
    profileStatus.value = 'failed';
    isRefreshing.value = false;
  } else if (s === 'pending' || s === 'running') {
    isRefreshing.value = true;
    if (profile.value) {
      profileStatus.value = 'stale';
    } else {
      profileStatus.value = 'pending';
    }
  }
});

const profileAlert = computed(() => {
  if (profileStatus.value === 'stale' && isRefreshing.value) {
    return {
      visible: true,
      type: 'info' as const,
      message:
        statusMessage.value ||
        'Refreshing your taste profile in the background. New results will appear automatically.',
      showRetry: false,
    };
  }

  if (profileStatus.value === 'failed') {
    return {
      visible: true,
      type: 'warning' as const,
      message: statusMessage.value || 'Unable to refresh your taste profile right now.',
      showRetry: !profile.value,
    };
  }

  return {
    visible: false,
    type: 'info' as const,
    message: '',
    showRetry: false,
  };
});

const loadProfile = async (silent = false) => {
  if (!silent) {
    loading.value = true;
  }
  try {
    const response = await api<TasteProfileResponse>('/user/taste-profile');
    favoritesCount.value = response.favoritesCount || 0;
    profileStatus.value = response.status || 'ready';
    isRefreshing.value = !!response.isRefreshing;
    statusMessage.value = response.message || '';

    if (response.exists) {
      fetchedProfile.value = response.profile || null;
    } else {
      fetchedProfile.value = null;
    }
  } catch (error) {
    console.error('Error loading taste profile:', error);
  } finally {
    loading.value = false;
  }
};

const refreshProfile = async () => {
  refreshing.value = true;
  try {
    const response = await csrfPost<TasteProfileRefreshResponse>('/api/user/compute-taste-profile');
    profileStatus.value = response.status || 'pending';
    isRefreshing.value = !!response.isRefreshing;
    statusMessage.value = response.message || 'Refreshing your taste profile in the background.';
    await loadProfile(true);
  } catch (error) {
    console.error('Error refreshing profile:', error);
    statusMessage.value = error instanceof Error ? error.message : 'Failed to refresh profile.';
    profileStatus.value = 'failed';
    isRefreshing.value = false;
  } finally {
    refreshing.value = false;
  }
};

onMounted(() => {
  if (!props.profileData) {
    void loadProfile();
  }
});

defineExpose({
  refreshProfile,
  refreshing,
  profile,
  profileStatus,
  isRefreshing,
});
</script>

<style scoped>
/* Hero ----------------------------------------------------------- */
.profile-hero {
  padding: 24px 4px 8px;
}

.hero-summary {
  font-size: 1.5rem;
  line-height: 1.45;
  font-weight: 500;
  margin: 0 0 24px;
  max-width: 780px;
  color: rgb(var(--v-theme-on-surface));
}

.stats-strip {
  display: flex;
  align-items: center;
  gap: 28px;
  flex-wrap: wrap;
  padding: 16px 20px;
  background-color: rgba(var(--color-surface-rgb), 0.4);
  border: 1px solid var(--color-primary-border);
  border-radius: var(--radius-lg, 12px);
  backdrop-filter: blur(10px);
}

.stat {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 80px;
}

.stat-value {
  font-size: 1.35rem;
  font-weight: 700;
  line-height: 1.1;
  background: var(--gradient-primary);
  -webkit-background-clip: text;
  -webkit-text-fill-color: transparent;
  background-clip: text;
}

.stat-label {
  font-size: 0.75rem;
  text-transform: uppercase;
  letter-spacing: 0.05em;
  color: rgba(var(--v-theme-on-surface), 0.6);
}

/* Section headers ------------------------------------------------ */
.section-header {
  display: flex;
  align-items: center;
  margin-bottom: 16px;
}

.section-title {
  font-size: 1.25rem;
  font-weight: 600;
  margin: 0;
  color: rgb(var(--v-theme-on-surface));
}

/* Chip rows ------------------------------------------------------ */
.chip-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

/* Staff carousel ------------------------------------------------- */
.staff-row {
  display: flex;
  gap: 24px;
  overflow-x: auto;
  padding: 4px 2px 12px;
  scrollbar-width: thin;
}

.staff-row::-webkit-scrollbar {
  height: 6px;
}

.staff-row::-webkit-scrollbar-thumb {
  background: rgba(var(--color-primary-rgb), 0.4);
  border-radius: 4px;
}

.staff-card {
  flex: 0 0 auto;
  width: 110px;
  text-align: center;
  text-decoration: none;
  color: inherit;
  transition: transform 0.15s ease;
}

.staff-card:hover {
  transform: translateY(-2px);
}

.staff-card:hover .staff-name {
  color: rgb(var(--v-theme-primary));
}

.staff-name {
  font-size: 0.9rem;
  font-weight: 500;
  margin-top: 10px;
  line-height: 1.25;
  word-break: break-word;
}

.staff-role {
  font-size: 0.75rem;
  opacity: 0.65;
  margin-top: 2px;
}

@media (max-width: 600px) {
  .hero-summary {
    font-size: 1.2rem;
  }
  .stats-strip {
    gap: 16px;
    padding: 14px 16px;
  }
  .stat {
    min-width: 70px;
  }
  .stat-value {
    font-size: 1.15rem;
  }
}
</style>
