<template>
  <NavProgressBar />
  <Transition name="login-alert-slide">
    <div v-if="showLoginAlert" class="login-required-alert">
      <span
        >Please <a href="#" class="login-required-alert__link" @click.prevent="handleLogin()">log in</a> to favorite or
        bookmark anime</span
      >
      <button class="login-required-alert__close" @click="showLoginAlert = false">&#x2715;</button>
    </div>
  </Transition>
  <router-view />
</template>

<script setup lang="ts">
import { watch } from 'vue';
import { useRouter, useRoute } from 'vue-router';
import { useLoginRequired } from '@/composables/useLoginRequired';
import { useAuth } from '@/composables/useAuth';
import { useFavorites } from '@/composables/useFavorites';
import { useAppTheme } from '@/composables/useTheme';
import { useFilterMetadata } from '@/composables/useFilterMetadata';

const { showLoginAlert, commitPendingAction } = useLoginRequired();
const { loginWithGoogle, isAuthenticated, loading: authLoading } = useAuth();

const handleLogin = () => {
  commitPendingAction();
  loginWithGoogle();
};

// New-user onboarding: once auth resolves, send a freshly signed-in user with no
// favorites to the "For You" onboarding feed so they can cross the
// personalization gate. Fires at most once per browser (localStorage flag) and
// only from the landing route, so it never hijacks a deep link.
const router = useRouter();
const route = useRoute();
const ONBOARD_FLAG = 'anigraph_welcome_seen';

const maybeOnboard = async () => {
  if (authLoading.value || !isAuthenticated.value) return;
  if (localStorage.getItem(ONBOARD_FLAG)) return;
  // Wait until the user is actually on the landing route before evaluating — and
  // only burn the once-per-browser flag here, not earlier. A new user whose first
  // authenticated view is a deep link (e.g. a shared /anime/:id) is left untouched
  // and still gets onboarded when they later reach home, rather than being
  // silently opted out. Set synchronously (before the await) so a rapid
  // second invocation short-circuits at the flag check above.
  if (route.path !== '/' && route.path !== '/home') return;
  localStorage.setItem(ONBOARD_FLAG, '1');
  const { fetchFavorites, favoritedAnimeIds, favoritesLoaded } = useFavorites();
  await fetchFavorites();
  // fetchLists swallows request errors, leaving favorites empty. Only act on a
  // confirmed load — otherwise a transient failure would (a) shove an existing
  // user with favorites into onboarding and (b) burn the once-per-browser flag.
  // Unburn it so onboarding gets re-evaluated on a later visit.
  if (!favoritesLoaded.value) {
    localStorage.removeItem(ONBOARD_FLAG);
    return;
  }
  if (favoritedAnimeIds.value.size === 0) {
    router.replace('/welcome');
  }
};

// Watch the route as well as auth state: onboarding must re-check on navigation
// so arriving at the landing route later (after a deep-link entry) still fires.
// Every non-landing navigation is a cheap no-op (returns before any await), and
// once the flag is set the whole function short-circuits.
watch([authLoading, isAuthenticated, () => route.path], maybeOnboard, { immediate: true });

// Theme init (replaces theme-init.client.ts plugin)
const { applyTheme } = useAppTheme();
const savedTheme = localStorage.getItem('anigraph_theme') || 'scholar-light';
applyTheme(savedTheme);

// Preload filter metadata eagerly so it's ready by the time overview/anime pages need it
const { loadFilterMetadata, filterMetadataLoaded, loadingFilterMetadata } = useFilterMetadata();
if (!filterMetadataLoaded.value && !loadingFilterMetadata.value) {
  loadFilterMetadata();
}
</script>

<style>
.login-required-alert {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  z-index: 10000;
  background: var(--color-error);
  color: var(--color-text);
  padding: 12px 20px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  font-size: 0.95rem;
  box-shadow: var(--shadow-sm);
}

.login-required-alert__link {
  color: var(--color-text);
  font-weight: 700;
  text-decoration: underline;
  cursor: pointer;
}

.login-required-alert__link:hover {
  opacity: 0.85;
}

.login-required-alert__close {
  background: none;
  border: none;
  color: var(--color-text);
  font-size: 1.1rem;
  cursor: pointer;
  opacity: 0.7;
  margin-left: 12px;
  line-height: 1;
  padding: 0;
}

.login-required-alert__close:hover {
  opacity: 1;
}

.login-alert-slide-enter-active {
  transition: transform 0.3s ease;
}

.login-alert-slide-enter-from {
  transform: translateY(-100%);
}

.login-alert-slide-leave-active {
  transition: opacity 0.3s ease;
}

.login-alert-slide-leave-to {
  opacity: 0;
}
</style>
