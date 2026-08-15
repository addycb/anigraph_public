import type { AnimeSearchResponse, UnifiedAnimeSearchResponse } from '@/types/api'
import { api } from '@/utils/api-core'

export function searchAnime(query: string, params?: Record<string, string | number | boolean>) {
  return api<AnimeSearchResponse>('/anime/search', {
    params: {
      q: query,
      ...(params || {}),
    },
  })
}

export function searchUnifiedAnime(query: string, limit = 8) {
  return api<UnifiedAnimeSearchResponse>('/search/unified', {
    params: { q: query, limit },
  })
}
