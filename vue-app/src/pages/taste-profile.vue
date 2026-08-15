<template>
  <v-app>
    <AppBar />

    <v-main>
      <v-container class="taste-container">
        <!-- Page Header -->
        <ViewToolbar>
          <template #left>
            <div class="page-title-section">
              <div class="d-flex align-center">
                <v-icon color="primary" size="28" class="mr-2">mdi-chart-box</v-icon>
                <h1 class="text-h5 font-weight-bold mb-0 page-title-gradient">Your Taste Profile</h1>
              </div>
              <p class="text-caption text-medium-emphasis ml-9 mb-0">A snapshot of what you love</p>
            </div>
          </template>
          <template v-if="isAuthenticated" #right>
            <v-tooltip location="bottom">
              <template #activator="{ props: tipProps }">
                <v-btn
                  v-bind="tipProps"
                  icon="mdi-refresh"
                  variant="text"
                  size="small"
                  :loading="profileRef?.refreshing"
                  @click="profileRef?.refreshProfile()"
                />
              </template>
              <span>{{ refreshTooltip }}</span>
            </v-tooltip>
          </template>
        </ViewToolbar>

        <!-- Auth Loading State -->
        <v-row v-if="authLoading">
          <v-col cols="12" class="text-center py-12">
            <v-progress-circular indeterminate color="primary" size="64" />
          </v-col>
        </v-row>

        <!-- Not Logged In: sample profile preview -->
        <template v-else-if="!isAuthenticated">
          <v-alert type="info" variant="tonal" class="mb-6 demo-banner">
            <div class="d-flex flex-column flex-sm-row align-sm-center ga-3">
              <div class="flex-grow-1">
                <div class="text-subtitle-1 font-weight-bold">This is a sample profile</div>
                <div class="text-body-2">Log in to generate yours from your own favorites.</div>
              </div>
              <AuthButton />
            </div>
          </v-alert>

          <TasteProfile :profile-data="sampleProfile" />
        </template>

        <!-- Authenticated: real profile -->
        <TasteProfile v-else ref="profileRef" @start-favoriting="navigateToFavorites" />
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue';
import { useRouter } from 'vue-router';
import { useAuth } from '@/composables/useAuth';
import TasteProfile from '@/components/TasteProfile.vue';

const { isAuthenticated, loading: authLoading } = useAuth();
const router = useRouter();

const profileRef = ref<InstanceType<typeof TasteProfile> | null>(null);

const navigateToFavorites = () => {
  router.push('/favorites');
};

const refreshTooltip = computed(() => {
  const last = profileRef.value?.profile?.lastComputed;
  if (!last) return 'Refresh profile';
  const ts = new Date(last);
  if (Number.isNaN(ts.getTime())) return 'Refresh profile';
  const diffMs = Date.now() - ts.getTime();
  const mins = Math.floor(diffMs / 60000);
  if (mins < 1) return 'Updated just now · click to refresh';
  if (mins < 60) return `Updated ${mins}m ago · click to refresh`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `Updated ${hours}h ago · click to refresh`;
  const days = Math.floor(hours / 24);
  return `Updated ${days}d ago · click to refresh`;
});

const sampleProfile = {
  tasteSummary: 'You gravitate toward auteur-driven stories with layered worlds and bittersweet endings.',
  totalFavorites: 24,
  preferredGenres: ['Action', 'Drama', 'Sci-Fi', 'Thriller', 'Psychological'],
  preferredTags: [],
  preferredEra: '2010s',
  hiddenPatterns: [],
  topStaff: [
    { id: 1, anilist_id: 113371, name_en: 'Yuzuru Tachikawa', primary_occupations: ['Director'] },
    { id: 2, anilist_id: 105635, name_en: 'Yoshimichi Kameda', primary_occupations: ['Animator'] },
    { id: 3, anilist_id: 95508, name_en: 'Yoko Kanno', primary_occupations: ['Composer'] },
    { id: 4, anilist_id: 97349, name_en: 'Hiroyuki Imaishi', primary_occupations: ['Director'] },
  ],
  topStudios: [
    { name: 'Bones', routeName: 'bones' },
    { name: 'Madhouse', routeName: 'MADHOUSE' },
    { name: 'Wit Studio', routeName: 'WIT STUDIO' },
    { name: 'Trigger', routeName: 'TRIGGER' },
    { name: 'MAPPA' },
  ],
};
</script>

<style scoped>
.taste-container {
  max-width: 1100px;
}

.page-title-section {
  display: flex;
  flex-direction: column;
  gap: 2px;
  flex-shrink: 0;
}

.page-title-gradient {
  background: var(--gradient-primary);
  -webkit-background-clip: text;
  -webkit-text-fill-color: transparent;
  background-clip: text;
}

.demo-banner {
  border: 1px solid var(--color-primary-border);
}
</style>
