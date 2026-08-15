import type {
  AnimeDetailResponse,
  CollaborativeAnimeResponse,
  CompareAnimeResponse,
  RelationsResponse,
  SakugaPayload,
  SimilarAnimeResponse,
  SimilarOpsPayload,
  ModelPicksData,
  ClustersData,
  ClusterDetailData,
} from '@/types/api'
import type { GraphData } from '@/types/graph'
import { api, type ApiResponse } from '@/utils/api-core'
import { decodeGraphData } from '@/utils/graphPayload'

type EntityId = string | number

export function getAnimeById<TResponse = AnimeDetailResponse>(id: EntityId) {
  return api<ApiResponse<TResponse>>(`/anime/${encodeURIComponent(String(id))}`)
}

export function getCompareAnimeById(id: EntityId) {
  return getAnimeById<CompareAnimeResponse>(id)
}

export async function getAnimeGraph(id: EntityId) {
  const response = await api<ApiResponse<GraphData>>(`/graph/${encodeURIComponent(String(id))}`)
  return {
    ...response,
    data: decodeGraphData(response.data),
  }
}

export function getAnimeRelations(id: EntityId) {
  return api<RelationsResponse>(`/anime/${encodeURIComponent(String(id))}/relations`)
}

export function getAnimeSimilar(id: EntityId) {
  return api<ApiResponse<SimilarAnimeResponse[]>>(`/anime/${encodeURIComponent(String(id))}/similar`)
}

export function getAnimeCollaborative(id: EntityId, limit = 18, includeAdult = true) {
  return api<ApiResponse<CollaborativeAnimeResponse[]>>(`/anime/${encodeURIComponent(String(id))}/collaborative`, {
    params: {
      limit: String(limit),
      includeAdult: String(includeAdult),
    },
  })
}

export function getAnimeModelPicks(id: EntityId, includeAdult = true) {
  return api<ApiResponse<ModelPicksData>>(`/anime/${encodeURIComponent(String(id))}/model-picks`, {
    params: {
      includeAdult: String(includeAdult),
    },
  })
}

export function getClusters(includeAdult = true, limit = 6) {
  return api<ApiResponse<ClustersData>>('/clusters', {
    params: {
      includeAdult: String(includeAdult),
      limit: String(limit),
    },
  })
}

export function getClusterDetail(id: EntityId, includeAdult = true, limit = 0, bridgeLimit = 30, offset = 0) {
  return api<ApiResponse<ClusterDetailData>>(`/clusters/${encodeURIComponent(String(id))}`, {
    params: {
      includeAdult: String(includeAdult),
      limit: String(limit),
      offset: String(offset),
      bridgeLimit: String(bridgeLimit),
    },
  })
}

export function getAnimeSakuga(id: EntityId, page: number, limit: number) {
  return api<ApiResponse<SakugaPayload>>(`/anime/${encodeURIComponent(String(id))}/sakuga`, {
    params: { page, limit },
  })
}

export function getAnimeSimilarOps(id: EntityId, page: number) {
  return api<ApiResponse<SimilarOpsPayload>>(`/anime/${encodeURIComponent(String(id))}/similar-ops`, {
    params: { page },
  })
}

export interface CompareBatchData {
  anime: Record<string, CompareAnimeResponse | null>
  graphs: Record<string, GraphData | null>
  relations: Record<string, RelationsResponse['data'] | null>
}

export async function getCompareBatch(ids: EntityId[]) {
  const response = await api<ApiResponse<CompareBatchData>>('/compare', {
    params: { ids: ids.join(',') },
    // Fans out to 12 parallel queries (up to 4 ids × 3 endpoints); allow extra headroom.
    timeoutMs: 60000,
  })
  if (response.success && response.data) {
    const decoded: Record<string, GraphData | null> = {}
    for (const [key, raw] of Object.entries(response.data.graphs || {})) {
      decoded[key] = raw ? decodeGraphData(raw) : null
    }
    response.data.graphs = decoded
  }
  return response
}

export interface CompareSimilarOpPair {
  a: number
  b: number
  aOpNumber: number
  bOpNumber: number
  similarity: number
}

export function getCompareSimilarOps(ids: EntityId[]) {
  return api<ApiResponse<{ pairs: CompareSimilarOpPair[] }>>('/compare/similar-ops', {
    params: { ids: ids.join(',') },
  })
}
