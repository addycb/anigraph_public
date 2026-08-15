import type { AnimeSummary } from '@/types/entities'
import type { ApiResponse, ApiResultsResponse } from '@/utils/api-core'

export interface CompareSearchAnime {
  id: number | string
  title?: string
  titleEnglish?: string
  titleRomaji?: string
  coverImage?: string
  format?: string
  seasonYear?: number
}

export type UnifiedAnimeSearchResponse = ApiResultsResponse<{
  anime?: CompareSearchAnime[]
}>

export type AnimeSearchResponse = ApiResponse<AnimeSummary[]>
