import type { AnimeSummary } from '@/types/entities'
import type { ApiResponse } from '@/utils/api-core'

export interface HiddenPattern {
  pattern: string
  confidence: number
  evidence: string[]
  insight: string
  surprise: 'high' | 'medium' | 'low'
}

export interface TasteProfileStaff {
  id: number
  anilist_id: number
  name_en?: string | null
  image_medium?: string | null
  primary_occupations?: string[]
}

export interface TasteProfileStudio {
  name: string
}

export interface TasteProfileData {
  tasteSummary: string
  totalFavorites: number
  preferredGenres: string[]
  preferredTags: string[]
  preferredEra: string
  hiddenPatterns: HiddenPattern[]
  topStaff: TasteProfileStaff[]
  topStudios: TasteProfileStudio[]
  lastComputed?: string
}

export interface ListAnalysisResponse {
  exists?: boolean
  profile?: TasteProfileData | null
  data?: AnimeSummary[]
  total?: number
  status?: string
  isRefreshing?: boolean
  message?: string
}

export interface RecommendationsResponse {
  data: AnimeSummary[]
  total?: number
  status?: string
  isRefreshing?: boolean
  message?: string
}

export interface SharedList {
  id: number
  name: string
  description?: string
}

export type SharedListResponse = ApiResponse<{
  list: SharedList
  items: AnimeSummary[]
}>

export interface PublicList {
  id: number
  name: string
  description?: string | null
  itemCount: number
  previews: string[]
  shareToken: string
}

export type PublicListsResponse = ApiResponse<PublicList[]>
