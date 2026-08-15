import type { ListAnalysisResponse, RecommendationsResponse, SharedListResponse } from '@/types/api'
import { api } from '@/utils/api-core'

type EntityId = string | number

export function getUserListTasteProfile(listId: EntityId) {
  return api<ListAnalysisResponse>(`/user/lists/${encodeURIComponent(String(listId))}/taste-profile`)
}

export function getUserListRecommendations(listId: EntityId) {
  return api<RecommendationsResponse>(`/user/lists/${encodeURIComponent(String(listId))}/recommendations`)
}

export function getSharedList(shareToken: string, includeAdult: boolean) {
  return api<SharedListResponse>(`/lists/share/${encodeURIComponent(shareToken)}`, {
    params: { includeAdult: String(includeAdult) },
  })
}

export function getSharedListTasteProfile(listId: EntityId) {
  return api<ListAnalysisResponse>(`/lists/${encodeURIComponent(String(listId))}/taste-profile`)
}

export function getSharedListRecommendations(listId: EntityId) {
  return api<ListAnalysisResponse>(`/lists/${encodeURIComponent(String(listId))}/recommendations`)
}
