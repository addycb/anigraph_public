/**
 * Session-cached personalization eligibility (GET /api/user/personalization).
 *
 * home, staff, studio, and favorites each want the same answer on mount to
 * decide whether to default their sort to "For You"; without caching, every
 * mount pays a network round trip for a value that only changes when the
 * user's favorites cross the reranker gate. The cache is invalidated on
 * favorites changes (see useLists) and force-refreshable (welcome onboarding).
 */
import { ref } from 'vue'
import { api } from '@/utils/api'

const eligible = ref<boolean | null>(null) // null = not yet known
let inflight: Promise<boolean> | null = null

export function usePersonalization() {
  /**
   * Cached eligibility. Resolves instantly once known; concurrent callers
   * share one request. `force` bypasses the cache (used right after the
   * favorites count crosses the gate).
   */
  const fetchEligibility = (force = false): Promise<boolean> => {
    if (!force) {
      if (eligible.value !== null) return Promise.resolve(eligible.value)
      if (inflight) return inflight
    }
    inflight = api<{ eligible: boolean }>('/user/personalization')
      .then(res => {
        eligible.value = res.eligible
        return res.eligible
      })
      .catch(() => eligible.value ?? false) // failures are not cached
      .finally(() => {
        inflight = null
      })
    return inflight
  }

  /** Drop the cached answer — the favorites set changed, the gate may have moved. */
  const invalidate = () => {
    eligible.value = null
  }

  /** Seed from another response that already carries eligibility (e.g. the onboarding feed). */
  const seed = (value: boolean) => {
    eligible.value = value
  }

  return { eligible, fetchEligibility, invalidate, seed }
}
