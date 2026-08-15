/**
 * Composable for syncing user preferences (theme, adult content) with the server.
 * Only active for authenticated users.
 * Signed-out users continue using localStorage only.
 */

import { api } from '@/utils/api'
import { useCsrf } from '@/composables/useCsrf'
import { useAppTheme } from '@/composables/useTheme'
import { useSettings } from '@/composables/useSettings'

export const useUserPreferences = () => {
  const { getCsrfHeaders } = useCsrf()
  const { applyTheme } = useAppTheme()
  const { setIncludeAdult } = useSettings()

  /**
   * Apply already-fetched preferences locally (e.g. the copy folded into the
   * /auth/me response). Directly sets shared state to avoid a server re-save.
   */
  const applyPreferences = (data: { theme: string; includeAdult: boolean }) => {
    // Apply theme: update shared theme state + localStorage + CSS vars
    localStorage.setItem('anigraph_theme', data.theme)
    applyTheme(data.theme)

    // Apply adult content setting through shared state.
    setIncludeAdult(data.includeAdult)
  }

  /**
   * Load preferences from server and apply them locally.
   */
  const loadPreferences = async () => {
    try {
      const data = await api<{ theme: string; includeAdult: boolean }>('/user/preferences')
      applyPreferences(data)
    } catch {
      // Silently fail -- localStorage values remain as fallback
    }
  }

  /**
   * Save one or both preferences to the server (fire-and-forget).
   * Failures are silent -- localStorage already has the updated value.
   */
  const savePreferences = async (prefs: { theme?: string; includeAdult?: boolean }) => {
    try {
      const headers = await getCsrfHeaders()
      await api('/user/preferences', {
        method: 'PATCH',
        headers,
        body: JSON.stringify(prefs),
      })
    } catch {
      // Silently fail
    }
  }

  return { applyPreferences, loadPreferences, savePreferences }
}
