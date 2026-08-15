<template>
  <v-app>
    <AppBar />

    <v-main class="settings-page">
      <v-container class="settings-container">
        <h1 class="text-h4 font-weight-bold mb-6">Settings</h1>

        <v-card class="settings-card">
          <!-- Theme -->
          <div class="settings-section">
            <div class="settings-row">
              <div class="settings-row-left">
                <v-icon color="primary" size="20">mdi-palette</v-icon>
                <div>
                  <div class="text-body-1 font-weight-medium">Theme</div>
                  <div class="text-caption text-medium-emphasis">App color scheme</div>
                </div>
              </div>
            </div>
            <div class="theme-grid">
              <button
                v-for="theme in visibleThemes"
                :key="theme.id"
                class="theme-chip"
                :class="{ active: currentAppTheme === theme.id }"
                @click="handleThemeChange(theme.id)"
              >
                <span class="theme-dot" :style="{ background: theme.primary }"></span>
                {{ theme.name }}
              </button>
            </div>
          </div>

          <v-divider />

          <!-- Adult Content -->
          <div ref="adultRowEl" class="settings-row" :class="{ 'settings-row--highlight': highlightAdult }">
            <div class="settings-row-left">
              <v-icon color="primary" size="20">mdi-eye-off-outline</v-icon>
              <div>
                <div class="text-body-1 font-weight-medium">Adult Content</div>
                <div class="text-caption text-medium-emphasis">Show in search and browsing</div>
              </div>
            </div>
            <v-switch
              :model-value="includeAdult"
              color="primary"
              hide-details
              density="compact"
              @update:model-value="handleToggle"
            />
          </div>
        </v-card>

        <div class="text-caption text-medium-emphasis mt-4 d-flex align-center justify-center">
          <v-icon size="14" class="mr-1">mdi-information-outline</v-icon>
          {{ isAuthenticated ? 'Settings are synced to your account.' : 'Settings are saved locally in your browser.' }}
        </div>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { useSettings } from '@/composables/useSettings';
import { useAnalytics } from '@/composables/useAnalytics';
import { useAppTheme } from '@/composables/useTheme';
import { useAuth } from '@/composables/useAuth';
import { useUserPreferences } from '@/composables/useUserPreferences';

const { includeAdult, setIncludeAdult } = useSettings();
const { trackSettingsChange } = useAnalytics();
const { currentTheme: currentAppTheme, themes: allThemes, setTheme: setAppTheme } = useAppTheme();
const { isAuthenticated } = useAuth();
const { savePreferences } = useUserPreferences();

const visibleThemes = computed(() => allThemes);

const handleThemeChange = (themeId: string) => {
  setAppTheme(themeId);
  if (isAuthenticated.value) savePreferences({ theme: themeId });
};

const route = useRoute();
const router = useRouter();
const adultRowEl = ref<HTMLElement | null>(null);
const highlightAdult = ref(false);

onMounted(() => {
  if (route.query.highlight !== 'adult') return;
  highlightAdult.value = true;
  adultRowEl.value?.scrollIntoView({ behavior: 'smooth', block: 'center' });
  // Strip the query so a refresh doesn't re-trigger the pulse
  router.replace({ query: { ...route.query, highlight: undefined } });
  setTimeout(() => {
    highlightAdult.value = false;
  }, 2600);
});

const handleToggle = (value: boolean | null) => {
  if (value === null) return;
  setIncludeAdult(value);
  trackSettingsChange('includeAdult', value);
  if (isAuthenticated.value) savePreferences({ includeAdult: value });
};

document.title = 'Settings - Anigraph';
</script>

<style scoped>
.settings-page {
  background-color: var(--color-bg);
  min-height: 100dvh;
}

.settings-container {
  max-width: 560px !important;
  padding-top: 40px;
}

.settings-card {
  background: var(--gradient-surface-card) !important;
  backdrop-filter: blur(10px);
  border: 1px solid var(--color-primary-border) !important;
  border-radius: 12px !important;
  overflow: visible;
}

.settings-section {
  padding: 20px 24px;
}

.settings-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 20px 24px;
  gap: 16px;
}

.settings-section .settings-row {
  padding: 0 0 16px;
}

.settings-row--highlight {
  animation: settings-highlight-pulse 2.6s ease-out;
  border-radius: 0 0 12px 12px;
}

@keyframes settings-highlight-pulse {
  0%,
  45% {
    background: rgba(var(--v-theme-warning), 0.14);
    box-shadow: inset 0 0 0 1.5px rgba(var(--v-theme-warning), 0.55);
  }
  100% {
    background: transparent;
    box-shadow: inset 0 0 0 1.5px transparent;
  }
}

.settings-row-left {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-shrink: 0;
}

.theme-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(120px, 1fr));
  gap: 8px;
}

.theme-chip {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px 14px;
  border-radius: 10px;
  border: 1.5px solid rgba(var(--color-text-rgb), 0.1);
  background: transparent;
  color: rgba(var(--color-text-rgb), 0.8);
  font-size: 0.85rem;
  cursor: pointer;
  transition: all 0.2s ease;
  white-space: nowrap;
}

.theme-chip:hover {
  border-color: rgba(var(--color-text-rgb), 0.25);
  background: rgba(var(--color-text-rgb), 0.05);
}

.theme-chip.active {
  border-color: var(--color-primary);
  background: rgba(var(--color-text-rgb), 0.04);
  color: var(--color-text);
}

.theme-dot {
  width: 16px;
  height: 16px;
  border-radius: 50%;
  flex-shrink: 0;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.2);
}
</style>
