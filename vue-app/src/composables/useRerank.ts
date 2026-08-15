/**
 * Composable for interest-based reranking of an explicit candidate set (the
 * "For You" sort on studio / staff pages). Calls POST /api/user/rerank and
 * returns a rank-index lookup the page uses to resort items it already has.
 */
import { ref } from 'vue'
import { useCsrf } from '@/composables/useCsrf'

interface RerankResponse {
  personalized: boolean
  order: number[]
}

export function useRerank() {
  const { csrfPost } = useCsrf()
  const loading = ref(false)

  /**
   * Fetch a personalized ordering for the given anilist ids.
   * Returns a Map<anilistId, rankIndex> when the user qualifies, else null
   * (caller should keep its default sort).
   */
  const fetchRerankOrder = async (animeIds: number[]): Promise<Map<number, number> | null> => {
    if (animeIds.length === 0) return null
    loading.value = true
    try {
      const res = await csrfPost<RerankResponse>('/user/rerank', { anime_ids: animeIds })
      if (!res.personalized || !res.order?.length) return null
      const rank = new Map<number, number>()
      res.order.forEach((id, idx) => rank.set(id, idx))
      return rank
    } catch (e) {
      console.error('rerank failed', e)
      return null
    } finally {
      loading.value = false
    }
  }

  return { fetchRerankOrder, loading }
}
