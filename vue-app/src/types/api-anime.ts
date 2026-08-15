import type { AnimeRelation, AnimeSummary, FranchiseRef, StaffCredit } from '@/types/entities'
import type { ApiResponse } from '@/utils/api-core'

export interface SakugaClip {
  postId: number | string
  fileUrl?: string
  fileExt?: string | null
  previewUrl?: string
  rating?: string | null
}

export interface SakugaPagination {
  total?: number
}

export interface SakugaPayload {
  posts: SakugaClip[]
  pagination: SakugaPagination | null
}

export interface AnimeDetailResponse extends AnimeSummary {
  wikipediaProductionHtml?: string | null
  staff?: StaffCredit[]
}

export interface SimilarAnimeResponse extends AnimeSummary {
  similarity?: number
}

export interface CollaborativeAnimeResponse extends AnimeSummary {
  similarity?: number
}

export interface OmegaClusterAnimeResponse extends AnimeSummary {
  similarity?: number
}

export interface UltraGCNDirectAnimeResponse extends AnimeSummary {
  similarity?: number
}

export interface ModelPicksItem extends AnimeSummary {
  similarity?: number
  clusterId?: number
}

export interface ModelPicksData {
  shelf: ModelPicksItem[]
  direct: ModelPicksItem[]
}

export interface ClusterSummary {
  id: number
  size: number
  representative: ModelPicksItem[]
}

export interface ClustersData {
  modelVersion: number
  clusters: ClusterSummary[]
}

export interface ClusterDetailData {
  id: number
  size: number
  modelVersion: number
  items: ModelPicksItem[]
  bridges: ModelPicksItem[]
}

export interface SimilarOpItem {
  opNumber?: number
  similarOpNumber?: number
  anilistId?: number
  similarity?: number
  title?: string | null
  coverImage_extraLarge?: string | null
  coverImage_large?: string | null
  averageScore?: number | null
  format?: string | null
  seasonYear?: number | null
  description?: string | null
  similarTitleOp?: string | null
}

export interface SimilarOpsPayload {
  items?: SimilarOpItem[]
  titleOp?: string | null
}

export type SimilarOpsResponse = ApiResponse<SimilarOpsPayload | undefined>

export interface CompareAnimeResponse extends AnimeSummary {
  staff?: StaffCredit[]
  franchise?: FranchiseRef | null
  coverImage_large?: string
  coverImage_extraLarge?: string
  opCount?: number | null
}

export type AnimeResponse = ApiResponse<CompareAnimeResponse>

export type RelationsResponse = ApiResponse<AnimeRelation[]>

// /anime/genres-tags — flat envelope, no data field.
export interface GenresTagsResponse {
  success: boolean
  genres?: string[]
  tags?: string[]
}
