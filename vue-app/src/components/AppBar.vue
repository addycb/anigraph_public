<template>
  <v-app-bar app flat class="app-bar-modern" elevation="0">
    <!-- Logo/Brand -->
    <v-app-bar-title>
      <RouterLink to="/" class="brand-link">
        <v-icon size="32" color="primary">mdi-chart-bubble</v-icon>
        <span class="brand-text">Anigraph</span>
      </RouterLink>
    </v-app-bar-title>

    <v-spacer />

    <!-- Navigation -->
    <template v-if="!mobile">
      <!-- Browse Dropdown -->
      <v-menu open-on-hover offset-y transition="slide-y-transition">
        <template v-slot:activator="{ props }">
          <v-btn v-bind="props" variant="text" class="nav-btn">
            Browse
            <v-icon end size="small">mdi-chevron-down</v-icon>
          </v-btn>
        </template>
        <v-card class="dropdown-panel" elevation="8">
          <v-list class="py-0">
            <!-- Anime Section -->
            <v-list-subheader class="dropdown-header">
              <v-icon start color="primary">mdi-television-classic</v-icon>
              Anime
            </v-list-subheader>
            <v-list-item v-for="format in animeFormats" :key="format.value" :to="format.to" class="dropdown-item">
              <template v-slot:prepend>
                <v-icon :icon="format.icon" />
              </template>
              <v-list-item-title>{{ format.label }}</v-list-item-title>
            </v-list-item>

            <v-divider class="my-2" />

            <!-- Manga Section -->
            <v-list-subheader class="dropdown-header">
              <v-icon start color="secondary">mdi-book-open-variant</v-icon>
              Manga
            </v-list-subheader>
            <v-list-item v-for="format in mangaFormats" :key="format.value" :to="format.to" class="dropdown-item">
              <template v-slot:prepend>
                <v-icon :icon="format.icon" />
              </template>
              <v-list-item-title>{{ format.label }}</v-list-item-title>
            </v-list-item>
          </v-list>
        </v-card>
      </v-menu>

      <!-- Discover Dropdown -->
      <v-menu open-on-hover offset-y transition="slide-y-transition">
        <template v-slot:activator="{ props }">
          <v-btn v-bind="props" variant="text" class="nav-btn">
            Discover
            <v-icon end size="small">mdi-chevron-down</v-icon>
          </v-btn>
        </template>
        <v-card class="dropdown-panel" elevation="8">
          <v-list class="py-0">
            <v-list-item
              v-for="item in discoverItems"
              :key="item.value"
              :to="item.to"
              class="dropdown-item"
              @click="item.action === 'random' ? goToRandom() : undefined"
            >
              <template v-slot:prepend>
                <v-icon :icon="item.icon" />
              </template>
              <v-list-item-title>{{ item.label }}</v-list-item-title>
              <v-list-item-subtitle v-if="item.subtitle">{{ item.subtitle }}</v-list-item-subtitle>
            </v-list-item>
          </v-list>
        </v-card>
      </v-menu>

      <!-- Search Button -->
      <v-btn icon variant="text" class="nav-btn-icon" @click="onSearchButtonClick">
        <v-icon>mdi-magnify</v-icon>
      </v-btn>

      <!-- Theme Picker -->
      <v-menu :close-on-content-click="false" offset-y transition="slide-y-transition">
        <template v-slot:activator="{ props }">
          <v-btn v-bind="props" icon variant="text" class="nav-btn-icon">
            <v-icon>mdi-palette</v-icon>
          </v-btn>
        </template>
        <v-card class="dropdown-panel" elevation="8">
          <v-card-text class="pa-3">
            <div class="text-caption text-medium-emphasis mb-2">Theme</div>
            <div class="theme-options">
              <button
                v-for="theme in appThemes"
                :key="theme.id"
                class="theme-swatch"
                :class="{ active: currentAppTheme === theme.id }"
                :title="theme.name"
                @click="handleThemeChange(theme.id)"
              >
                <span class="swatch-color" :style="{ background: theme.primary }"></span>
                <span class="swatch-label">{{ theme.name }}</span>
              </button>
            </div>
          </v-card-text>
        </v-card>
      </v-menu>

      <!-- Settings Button -->
      <v-btn to="/settings" icon variant="text" class="nav-btn-icon" active-class="">
        <v-icon>mdi-cog</v-icon>
      </v-btn>

      <!-- Auth Button -->
      <AuthButton compact />
    </template>

    <!-- Mobile Menu Button -->
    <template v-else>
      <v-btn icon variant="text" class="nav-btn-icon" @click="onSearchButtonClick">
        <v-icon>mdi-magnify</v-icon>
      </v-btn>
      <v-app-bar-nav-icon @click="drawer = !drawer" />
    </template>
  </v-app-bar>

  <!-- Search Dialog -->
  <v-dialog
    v-model="searchDialog"
    max-width="700"
    transition="fade-transition"
    scrim="transparent"
    class="search-dialog-overlay"
  >
    <div class="search-dialog-content" @click="searchDialog = false">
      <SearchBar
        tracking-source="appbar"
        placeholder="Search works, staff, studios..."
        label=""
        autofocus
        @click.stop
        @navigate="searchDialog = false"
      />
    </div>
  </v-dialog>

  <!-- Mobile Full-Screen Menu -->
  <Teleport to="body">
    <Transition name="mobile-menu">
      <div v-if="mobile && drawer" class="mobile-menu-overlay" @click.self="drawer = false">
        <div class="mobile-menu">
          <!-- Header -->
          <div class="mobile-menu-header">
            <RouterLink to="/" class="brand-link" @click="drawer = false">
              <v-icon size="28" color="primary">mdi-chart-bubble</v-icon>
              <span class="brand-text" style="font-size: 1.25rem">Anigraph</span>
            </RouterLink>
            <v-btn icon variant="text" size="small" class="mobile-menu-close" @click="drawer = false">
              <v-icon>mdi-close</v-icon>
            </v-btn>
          </div>

          <!-- Scrollable Content -->
          <div class="mobile-menu-body">
            <!-- Browse Section -->
            <div class="mobile-menu-section">
              <button
                class="mobile-menu-section-header"
                @click="mobileSection = mobileSection === 'browse' ? '' : 'browse'"
              >
                <v-icon size="20">mdi-view-grid</v-icon>
                <span>Browse</span>
                <v-icon size="18" class="mobile-menu-chevron" :class="{ rotated: mobileSection === 'browse' }"
                  >mdi-chevron-down</v-icon
                >
              </button>
              <Transition name="section-expand">
                <div v-if="mobileSection === 'browse'" class="mobile-menu-section-content">
                  <div class="mobile-menu-sublabel">Anime</div>
                  <RouterLink
                    v-for="format in animeFormats"
                    :key="format.value"
                    :to="format.to"
                    class="mobile-menu-item"
                    @click="drawer = false"
                  >
                    <v-icon size="18" :icon="format.icon" />
                    <span>{{ format.label }}</span>
                  </RouterLink>
                  <div class="mobile-menu-sublabel" style="margin-top: 8px">Manga</div>
                  <RouterLink
                    v-for="format in mangaFormats"
                    :key="format.value"
                    :to="format.to"
                    class="mobile-menu-item"
                    @click="drawer = false"
                  >
                    <v-icon size="18" :icon="format.icon" />
                    <span>{{ format.label }}</span>
                  </RouterLink>
                </div>
              </Transition>
            </div>

            <!-- Discover Section -->
            <div class="mobile-menu-section">
              <button
                class="mobile-menu-section-header"
                @click="mobileSection = mobileSection === 'discover' ? '' : 'discover'"
              >
                <v-icon size="20">mdi-compass</v-icon>
                <span>Discover</span>
                <v-icon size="18" class="mobile-menu-chevron" :class="{ rotated: mobileSection === 'discover' }"
                  >mdi-chevron-down</v-icon
                >
              </button>
              <Transition name="section-expand">
                <div v-if="mobileSection === 'discover'" class="mobile-menu-section-content">
                  <component
                    :is="item.action === 'random' ? 'button' : 'RouterLink'"
                    v-for="item in discoverItems"
                    :key="item.value"
                    :to="item.action !== 'random' ? item.to : undefined"
                    class="mobile-menu-item"
                    @click="item.action === 'random' ? (goToRandom(), (drawer = false)) : (drawer = false)"
                  >
                    <v-icon size="18" :icon="item.icon" />
                    <span>{{ item.label }}</span>
                  </component>
                </div>
              </Transition>
            </div>

            <!-- Quick Links -->
            <RouterLink to="/settings" class="mobile-menu-item" active-class="" @click="drawer = false">
              <v-icon size="18">mdi-cog</v-icon>
              <span>Settings</span>
            </RouterLink>

            <div class="mobile-menu-divider"></div>

            <!-- Theme -->
            <div class="mobile-menu-theme">
              <div class="mobile-menu-theme-row">
                <div class="mobile-menu-sublabel" style="padding: 0">Theme</div>
                <RouterLink to="/settings" class="mobile-menu-more" @click="drawer = false">
                  More
                  <v-icon size="14">mdi-chevron-right</v-icon>
                </RouterLink>
              </div>
              <div class="mobile-theme-swatches">
                <button
                  v-for="theme in mobileThemes"
                  :key="theme.id"
                  class="mobile-swatch"
                  :class="{ active: currentAppTheme === theme.id }"
                  :title="theme.name"
                  @click="handleThemeChange(theme.id)"
                >
                  <span class="mobile-swatch-dot" :style="{ background: theme.primary }"></span>
                </button>
              </div>
            </div>
          </div>

          <!-- Footer: inline profile -->
          <div class="mobile-menu-footer">
            <v-skeleton-loader v-if="authLoading" type="list-item-avatar" />

            <template v-else-if="isAuthenticated">
              <div class="mobile-menu-profile">
                <v-avatar v-if="user?.picture && !pictureError" size="36">
                  <v-img :src="user.picture" :alt="user?.name" @error="pictureError = true" />
                </v-avatar>
                <v-icon v-else size="36">mdi-account-circle</v-icon>
                <div class="mobile-menu-profile-text">
                  <div class="mobile-menu-profile-name">{{ user?.name }}</div>
                  <div class="mobile-menu-profile-email">{{ user?.email }}</div>
                </div>
              </div>
              <RouterLink to="/favorites" class="mobile-menu-item" @click="drawer = false">
                <v-icon size="18">mdi-bookmark-multiple</v-icon>
                <span>Favorites & Lists</span>
              </RouterLink>
              <RouterLink to="/taste-profile" class="mobile-menu-item" @click="drawer = false">
                <v-icon size="18">mdi-account-star</v-icon>
                <span>Taste Profile</span>
              </RouterLink>
              <RouterLink to="/recommendations" class="mobile-menu-item" @click="drawer = false">
                <v-icon size="18">mdi-heart-pulse</v-icon>
                <span>Recommended For You</span>
              </RouterLink>
              <button
                class="mobile-menu-item"
                @click="
                  logout();
                  drawer = false;
                "
              >
                <v-icon size="18">mdi-logout</v-icon>
                <span>Sign Out</span>
              </button>
            </template>

            <template v-else>
              <RouterLink :to="loginUrl" class="mobile-menu-item" @click="drawer = false">
                <v-icon size="18">mdi-login</v-icon>
                <span>Sign In</span>
              </RouterLink>
            </template>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { useDisplay } from 'vuetify';
import { useRoute, useRouter } from 'vue-router';
import { api, type ApiResponse } from '~/utils/api';
import { FORMAT_LABELS_PLURAL } from '~/utils/formatters';

// Define props and emits
const props = defineProps<{
  clickableTitle?: boolean;
  searchHandled?: boolean;
}>();

const emit = defineEmits<{
  titleClick: [];
  searchClick: [];
}>();

const onSearchButtonClick = () => {
  if (props.searchHandled) {
    emit('searchClick');
  } else {
    searchDialog.value = true;
  }
};

const router = useRouter();
const { includeAdult } = useSettings();
const { currentTheme: currentAppTheme, themes: allAppThemes, setTheme: setAppTheme } = useAppTheme();
const { user, loading: authLoading, isAuthenticated, logout } = useAuth();
const route = useRoute();
const pictureError = ref(false);
watch(
  () => user.value?.picture,
  () => {
    pictureError.value = false;
  },
);
const loginUrl = computed(() => {
  const currentPath = route.fullPath;
  if (currentPath === '/login' || currentPath.startsWith('/login?')) return '/login';
  return `/login?redirect=${encodeURIComponent(currentPath)}`;
});
const { savePreferences } = useUserPreferences();

const handleThemeChange = (themeId: string) => {
  setAppTheme(themeId);
  if (isAuthenticated.value) savePreferences({ theme: themeId });
};
const appThemes = computed(() =>
  allAppThemes.filter(t =>
    ['midnight', 'slate', 'healing', 'sakura-light', 'scholar-light', 'asiimov-light', 'strawberry'].includes(t.id),
  ),
);
const mobileThemes = computed(() => appThemes.value.slice(0, 6));

// Responsive - use Vuetify's display composable
const { mobile } = useDisplay();
const drawer = ref(false);
const searchDialog = ref(false);
const mobileSection = ref('');

// Safari fix: backdrop-filter elements can lose touch responsiveness after page resume
onMounted(() => {
  const isWebKit = 'webkitConvertPointFromNodeToPage' in window || /AppleWebKit/.test(navigator.userAgent);
  if (!isWebKit) return;

  const el = document.querySelector('.app-bar-modern') as HTMLElement | null;
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible' && el) {
      el.style.transform = 'translateZ(1px)';
      requestAnimationFrame(() => {
        el.style.transform = '';
      });
    }
  });
});

// Navigation Items
const animeFormats = [
  { label: 'All Anime', value: 'all', icon: 'mdi-animation', to: '/home?type=anime' },
  { label: FORMAT_LABELS_PLURAL.TV, value: 'tv', icon: 'mdi-television', to: '/home?type=anime&format=TV' },
  { label: FORMAT_LABELS_PLURAL.MOVIE, value: 'movie', icon: 'mdi-movie', to: '/home?type=anime&format=MOVIE' },
  { label: FORMAT_LABELS_PLURAL.OVA, value: 'ova', icon: 'mdi-disc', to: '/home?type=anime&format=OVA' },
  { label: FORMAT_LABELS_PLURAL.ONA, value: 'ona', icon: 'mdi-web', to: '/home?type=anime&format=ONA' },
  { label: FORMAT_LABELS_PLURAL.SPECIAL, value: 'special', icon: 'mdi-star', to: '/home?type=anime&format=SPECIAL' },
  {
    label: FORMAT_LABELS_PLURAL.TV_SHORT,
    value: 'tv_short',
    icon: 'mdi-television-classic',
    to: '/home?type=anime&format=TV_SHORT',
  },
  { label: FORMAT_LABELS_PLURAL.MUSIC, value: 'music', icon: 'mdi-music', to: '/home?type=anime&format=MUSIC' },
];

const mangaFormats = [
  { label: 'All Manga', value: 'all', icon: 'mdi-book-open-page-variant', to: '/home?type=manga' },
  { label: FORMAT_LABELS_PLURAL.MANGA, value: 'manga', icon: 'mdi-book', to: '/home?type=manga&format=MANGA' },
  {
    label: FORMAT_LABELS_PLURAL.NOVEL,
    value: 'novel',
    icon: 'mdi-book-alphabet',
    to: '/home?type=manga&format=NOVEL',
  },
  {
    label: FORMAT_LABELS_PLURAL.ONE_SHOT,
    value: 'one_shot',
    icon: 'mdi-book-outline',
    to: '/home?type=manga&format=ONE_SHOT',
  },
];

const discoverItems = [
  // { label: 'Public Lists', value: 'public-lists', icon: 'mdi-bookmark-multiple', to: '/lists/public', subtitle: 'Community anime collections' },
  {
    label: 'New Productions',
    value: 'new-productions',
    icon: 'mdi-new-box',
    to: '/new-productions',
    subtitle: 'Recently released works',
  },
  {
    label: 'Just Added',
    value: 'just-added',
    icon: 'mdi-clock-plus-outline',
    to: '/just-added',
    subtitle: 'Latest database entries',
  },
  { label: 'Top Rated', value: 'top', icon: 'mdi-trophy', to: '/top-rated', subtitle: 'Best of all time' },
  {
    label: 'Shelves',
    value: 'shelves',
    icon: 'mdi-view-grid-outline',
    to: '/shelves',
    subtitle: 'Collaborative clusters',
  },
  {
    label: 'Advanced Search',
    value: 'advanced',
    icon: 'mdi-filter-variant',
    to: '/home',
    subtitle: 'Find exactly what you want',
  },
  {
    label: 'Compare',
    value: 'compare',
    icon: 'mdi-scale-balance',
    to: '/compare',
    subtitle: 'Compare anime side by side',
  },
  {
    label: 'Random',
    value: 'random',
    icon: 'mdi-shuffle-variant',
    action: 'random',
    subtitle: 'Discover something new',
  },
];

// Random navigation
const goToRandom = async () => {
  try {
    // Fetch a random anime/manga
    const response = await api<ApiResponse<Array<{ id: string | number }>>>('/anime/popular', {
      params: {
        limit: 1,
        sort: 'random',
        includeAdult: includeAdult.value,
      },
    });

    if (response.success && response.data && response.data.length > 0) {
      const randomItem = response.data[0];
      // Navigate to the anime/manga page
      await router.push(`/anime/${randomItem.id}`);
      drawer.value = false;
    }
  } catch (error) {
    console.error('Error fetching random anime:', error);
  }
};
</script>

<style scoped>
.app-bar-modern {
  background: var(--gradient-surface) !important;
  backdrop-filter: blur(20px);
  border-bottom: 1px solid var(--color-primary-border);
  box-shadow: var(--shadow-md);
}

.brand-link {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  text-decoration: none;
  color: var(--color-text);
  transition: all var(--transition-base);
}

.brand-link:hover {
  transform: none;
}

.brand-text {
  font-size: 1.5rem;
  font-weight: 700;
  line-height: 1;
  white-space: nowrap;
  background: var(--gradient-primary);
  -webkit-background-clip: text;
  -webkit-text-fill-color: transparent;
  background-clip: text;
  padding-bottom: 4px;
}

.app-bar-modern :deep(.v-toolbar-title),
.app-bar-modern :deep(.v-toolbar-title__placeholder) {
  min-width: 0;
  overflow: visible;
}

.nav-btn {
  color: rgba(var(--color-text-rgb), 0.9) !important;
  text-transform: none;
  font-weight: 500;
  letter-spacing: 0.5px;
  margin: 0 4px;
  transition: all 0.3s ease;
}

.nav-btn:hover {
  background: var(--color-primary-muted) !important;
  color: var(--color-text) !important;
}

.nav-btn-icon {
  color: rgba(var(--color-text-rgb), 0.9) !important;
  transition: all 0.3s ease;
}

.nav-btn-icon:hover {
  background: var(--color-primary-muted) !important;
  color: var(--color-text) !important;
  transform: translateY(-2px);
}

/* Dropdown Panels */
.dropdown-panel {
  background: var(--gradient-surface-solid) !important;
  backdrop-filter: blur(20px);
  border: 1px solid var(--color-primary-border);
  margin-top: 8px;
  min-width: 250px;
  overflow: hidden;
}

.dropdown-header {
  color: rgba(var(--color-text-rgb), 0.7);
  font-weight: 600;
  font-size: 0.75rem;
  text-transform: uppercase;
  letter-spacing: 1px;
  padding: 12px 16px 8px;
  background: var(--color-primary-faint);
}

.dropdown-item {
  color: rgba(var(--color-text-rgb), 0.9);
  transition: all 0.2s ease;
  border-left: 3px solid transparent;
}

.dropdown-item:hover {
  background: var(--color-primary-muted) !important;
  border-left-color: var(--color-primary-border-accent);
}

.dropdown-item :deep(.v-list-item-title) {
  font-weight: 500;
}

.dropdown-item :deep(.v-list-item-subtitle) {
  font-size: 0.75rem;
  color: rgba(var(--color-text-rgb), 0.6);
}

/* Search Dialog */
.search-dialog-overlay :deep(.v-overlay__scrim) {
  opacity: 0 !important;
}

.search-dialog-content {
  padding: 16px;
  margin-top: 80px;
}

.search-dialog-content :deep(.v-autocomplete) {
  background: transparent;
}

.search-dialog-content :deep(.v-field) {
  background: rgba(var(--color-surface-rgb), 0.95) !important;
  backdrop-filter: blur(20px);
  border-radius: 28px !important;
  box-shadow:
    var(--shadow-lg),
    0 0 0 1px var(--color-primary-strong);
  transition: all var(--transition-base);
}

.search-dialog-content :deep(.v-field--focused) {
  box-shadow:
    var(--shadow-xl),
    0 0 0 2px var(--color-primary-border-focus);
}

.search-dialog-content :deep(.v-field__input) {
  color: var(--color-text);
  padding: 12px 16px;
  font-size: 1.1rem;
}

.search-dialog-content :deep(.v-field__input::placeholder) {
  color: rgba(var(--color-text-rgb), 0.6);
}

.search-dialog-content :deep(.v-icon) {
  color: rgba(var(--color-text-rgb), 0.8);
}

/* Style the autocomplete menu */
.search-dialog-content :deep(.v-overlay__content) {
  background: rgba(var(--color-surface-rgb), 0.98) !important;
  backdrop-filter: blur(20px);
  border-radius: 16px;
  margin-top: 8px;
  box-shadow: var(--shadow-lg);
}

.search-dialog-content :deep(.v-list) {
  background: transparent !important;
}

.search-dialog-content :deep(.v-list-item) {
  color: var(--color-text);
}

.search-dialog-content :deep(.v-list-item:hover) {
  background: var(--color-primary-medium) !important;
}

/* Animations */
@keyframes slideDown {
  from {
    opacity: 0;
    transform: translateY(-10px);
  }
  to {
    opacity: 1;
    transform: translateY(0);
  }
}

.dropdown-panel {
  animation: slideDown 0.2s ease;
}

/* Mobile Theme Swatches */
.mobile-theme-swatches {
  display: flex;
  gap: 8px;
  padding-top: 4px;
}

.mobile-swatch {
  width: 32px;
  height: 32px;
  border-radius: 50%;
  border: 2px solid transparent;
  background: transparent;
  cursor: pointer;
  display: flex;
  align-items: center;
  justify-content: center;
  transition: all 0.2s ease;
}

.mobile-swatch.active {
  border-color: var(--color-primary);
}

.mobile-swatch-dot {
  width: 22px;
  height: 22px;
  border-radius: 50%;
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.3);
}

/* Inline Theme Picker */
.theme-options {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.theme-swatch {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 2px solid transparent;
  background: transparent;
  cursor: pointer;
  transition: all 0.2s ease;
  width: 100%;
  text-align: left;
}

.theme-swatch:hover {
  background: rgba(var(--color-text-rgb), 0.06);
}

.theme-swatch.active {
  border-color: var(--color-primary);
  background: rgba(var(--color-text-rgb), 0.08);
}

.swatch-color {
  width: 20px;
  height: 20px;
  border-radius: 50%;
  flex-shrink: 0;
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.3);
}

.swatch-label {
  font-size: 0.85rem;
  color: rgba(var(--color-text-rgb), 0.9);
  white-space: nowrap;
}
</style>

<style>
/* Mobile Full-Screen Menu (unscoped — teleported to body) */
.mobile-menu-overlay {
  position: fixed;
  inset: 0;
  z-index: 9999;
  background: rgba(0, 0, 0, 0.5);
  backdrop-filter: blur(4px);
}

.mobile-menu {
  position: absolute;
  inset: 0;
  background: var(--gradient-surface-solid);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.mobile-menu-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 12px 16px;
  border-bottom: 1px solid var(--color-primary-border);
  flex-shrink: 0;
}

.mobile-menu-close {
  color: rgba(var(--color-text-rgb), 0.7) !important;
}

.mobile-menu-body {
  flex: 1;
  overflow-y: auto;
  padding: 8px 0;
  -webkit-overflow-scrolling: touch;
}

.mobile-menu-section {
  border-bottom: 1px solid var(--color-primary-border);
}

.mobile-menu-section-header {
  display: flex;
  align-items: center;
  gap: 12px;
  width: 100%;
  padding: 14px 20px;
  background: none;
  border: none;
  color: var(--color-text);
  font-size: 1rem;
  font-weight: 600;
  cursor: pointer;
  transition: background 0.2s;
}

.mobile-menu-section-header:active {
  background: var(--color-primary-muted);
}

.mobile-menu-chevron {
  margin-left: auto;
  transition: transform 0.25s ease;
  color: rgba(var(--color-text-rgb), 0.5);
}

.mobile-menu-chevron.rotated {
  transform: rotate(180deg);
}

.mobile-menu-section-content {
  padding: 0 12px 12px;
}

.mobile-menu-sublabel {
  font-size: 0.7rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 1px;
  color: rgba(var(--color-text-rgb), 0.5);
  padding: 8px 12px 4px;
}

.mobile-menu-item {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px;
  border-radius: 10px;
  color: rgba(var(--color-text-rgb), 0.9);
  text-decoration: none;
  font-size: 0.95rem;
  font-weight: 500;
  transition: background 0.15s;
  min-height: 44px;
  width: 100%;
  background: none;
  border: none;
  cursor: pointer;
  text-align: left;
}

.mobile-menu-item:active {
  background: var(--color-primary-muted);
}

.mobile-menu-divider {
  height: 1px;
  background: var(--color-primary-border);
  margin: 4px 16px;
}

.mobile-menu-theme {
  padding: 8px 20px 12px;
}

.mobile-menu-theme-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.mobile-menu-more {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  font-size: 0.8rem;
  font-weight: 500;
  color: var(--color-primary);
  text-decoration: none;
  padding: 4px 0;
}

.mobile-menu-footer {
  padding: 8px 12px 12px;
  border-top: 1px solid var(--color-primary-border);
  flex-shrink: 0;
}

.mobile-menu-profile {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 12px 12px;
}

.mobile-menu-profile-text {
  min-width: 0;
  flex: 1;
}

.mobile-menu-profile-name {
  font-size: 0.95rem;
  font-weight: 600;
  color: var(--color-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.mobile-menu-profile-email {
  font-size: 0.75rem;
  color: rgba(var(--color-text-rgb), 0.6);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* Section expand transition */
.section-expand-enter-active,
.section-expand-leave-active {
  transition: all 0.25s ease;
  overflow: hidden;
}

.section-expand-enter-from,
.section-expand-leave-to {
  opacity: 0;
  max-height: 0;
  padding-top: 0;
  padding-bottom: 0;
}

.section-expand-enter-to,
.section-expand-leave-from {
  opacity: 1;
  max-height: 600px;
}

/* Full menu transition */
.mobile-menu-enter-active {
  transition: opacity 0.25s ease;
}
.mobile-menu-enter-active .mobile-menu {
  transition: transform 0.3s cubic-bezier(0.16, 1, 0.3, 1);
}
.mobile-menu-leave-active {
  transition: opacity 0.2s ease;
}
.mobile-menu-leave-active .mobile-menu {
  transition: transform 0.2s ease-in;
}
.mobile-menu-enter-from {
  opacity: 0;
}
.mobile-menu-enter-from .mobile-menu {
  transform: translateY(-100%);
}
.mobile-menu-leave-to {
  opacity: 0;
}
.mobile-menu-leave-to .mobile-menu {
  transform: translateY(-100%);
}
</style>
