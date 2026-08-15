/**
 * Composable for authentication state management
 */

import { ref, computed, watch } from 'vue'
import { api } from '@/utils/api'
import { useCsrf } from '@/composables/useCsrf'
import { useUserPreferences } from '@/composables/useUserPreferences'

interface User {
  userId: string
  email: string
  name: string
  picture: string
  createdAt: string
}

interface AuthMeResponse {
  authenticated: boolean
  user?: User
  preferences?: { theme: string; includeAdult: boolean }
}

const user = ref<User | null>(null)
const loading = ref(true)
let initPromise: Promise<void> | null = null

/**
 * Resolves once the bootstrap auth check has settled (loading === false).
 *
 * Use this in page mounts that need a definitive isAuthenticated before
 * redirecting or fetching user-scoped data. Unlike calling fetchUser() again
 * (which re-fetches /auth/me and preferences whenever the boot fetch already
 * finished), this never issues a request: it returns immediately when auth is
 * resolved, or waits on the in-flight bootstrap fetch. The fetch always
 * settles loading=false in a finally, so the wait always terminates.
 *
 * Called from component setup/onMounted, the internal watcher is bound to the
 * component scope: if the component unmounts mid-wait the promise never
 * settles and the awaiting continuation simply never runs — which is the
 * desired behavior for mount-time redirects and fetches.
 */
const whenAuthResolved = (): Promise<void> => {
  if (!loading.value) return Promise.resolve()
  return new Promise(resolve => {
    const stop = watch(loading, stillLoading => {
      if (!stillLoading) {
        stop()
        resolve()
      }
    })
  })
}

export const useAuth = () => {
  const { csrfPost } = useCsrf()
  const isAuthenticated = computed(() => user.value !== null)

  /**
   * Fetch current user info
   */
  const fetchUser = async () => {
    if (initPromise) return initPromise

    const doFetch = async () => {
      loading.value = true
      try {
        const response = await api<AuthMeResponse>('/auth/me')
        if (response.authenticated && response.user) {
          user.value = response.user
          const { applyPreferences, loadPreferences } = useUserPreferences()
          if (response.preferences) {
            // Preferences ride along on /auth/me — apply without a second
            // round trip (this chain gates first paint on personalized pages).
            applyPreferences(response.preferences)
          } else {
            // Older backend without inline preferences: fall back to the
            // separate fetch.
            await loadPreferences()
          }
        } else {
          user.value = null
        }
      } catch (error) {
        console.error('Failed to fetch user:', error)
        user.value = null
      } finally {
        loading.value = false
        initPromise = null
      }
    }

    initPromise = doFetch()
    return initPromise
  }

  /**
   * Login with Google (redirects to OAuth flow)
   */
  const loginWithGoogle = (returnUrl?: string) => {
    // Store the return URL so we can redirect back after login
    const url = returnUrl || window.location.pathname + window.location.search
    document.cookie = `oauth_return_url=${encodeURIComponent(url)}; path=/; max-age=3600`

    // Redirect to Google OAuth
    window.location.href = '/api/auth/google/login'
  }

  /**
   * Logout
   */
  const logout = async () => {
    try {
      await csrfPost('/api/auth/logout')
      user.value = null

      // Redirect back to current page
      window.location.href = window.location.pathname + window.location.search
    } catch (error) {
      console.error('Logout failed:', error)
    }
  }

  return {
    user,
    loading,
    isAuthenticated,
    fetchUser,
    whenAuthResolved,
    loginWithGoogle,
    logout,
  }
}

// Eagerly resolve auth state on first import — all consumers
// see loading=true until this completes, preventing flash.
useAuth().fetchUser()
