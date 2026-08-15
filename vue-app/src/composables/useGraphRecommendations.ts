import { ref, shallowRef, computed, watch, nextTick } from 'vue'
import type { GraphNode, GraphLink, GraphData } from '@/types/graph'
import { api, type ApiResponse } from '@/utils/api'
import { stripNodePrefix } from '@/utils/graphHelpers'
import type { AnimeSummary } from '@/types/entities'

interface AnimeMetadata {
  id: number
  g?: number[]
  t?: number[]
  genres?: string[]
  tags?: string[]
}

interface LookupTables {
  genres: readonly string[]
  tags: readonly string[]
}

interface LookupMaps {
  genres: Map<string, number>
  tags: Map<string, number>
}

interface RecommendationItem extends Pick<AnimeSummary, 'averageScore' | 'description' | 'format' | 'seasonYear'> {
  anilistId: string
  title: string
  coverImage?: string
  similarity?: number
  categoryBreakdown?: Record<string, number>
}

interface RecommendationPagination {
  page: number
  limit: number
  total: number
  totalPages: number
  hasMore: boolean
}

interface RecommendationFilterCounts {
  genres: Record<string, number>
  tags: Record<string, number>
}

type RecommendationApiResponse = ApiResponse<{
  recommendations: RecommendationItem[]
  pagination: {
    total: number
  }
}>

export const useGraphRecommendations = (opts: {
  animeId: () => string
  defaultRecommendationMode?: () => 'filtered' | 'all' | 'recommended'
  graphData: () => GraphData | null
  filteredData: () => {
    nodes: GraphNode[]
    links: GraphLink[]
    center: string | number
  } | null
  filterMetadataLoaded: () => boolean
  loadingFilterMetadata: () => boolean
  loadFilterMetadata: () => Promise<void>
  getFilteredMetadata: (id: number) => AnimeMetadata[]
  useBitmaps: () => boolean
  lookupTables: () => LookupTables | null
  preGenreTagAnimeNodeIds: () => Set<number>
  categoryColors: Record<string, string>
  includeAdult: () => boolean
  graphAnimeMetadataMap: () => Map<number, AnimeMetadata>
  isInitialLoad: () => boolean
}) => {
  const ADULT_GENRES = ['Hentai', 'Ecchi']

  // Recommendation mode
  const recommendationMode = ref<'filtered' | 'all' | 'recommended'>(opts.defaultRecommendationMode?.() ?? 'filtered')

  // Pagination
  const currentPage = ref(1)
  const itemsPerPage = ref(6)

  // Recommended anime state (from API)
  const recommendedAnime = shallowRef<RecommendationItem[]>([])
  const recommendedLoading = ref(false)
  const recommendedPagination = ref<RecommendationPagination>({
    page: 1,
    limit: 6,
    total: 0,
    totalPages: 0,
    hasMore: false,
  })

  // Client-side cache
  const RECOMMENDED_PAGES_PER_FETCH = 3
  const recommendedCache = shallowRef<RecommendationItem[]>([])
  const recommendedCacheOffset = ref(-1)
  let recommendedRequestGeneration = 0

  // Genre/Tag filtering for recommendations
  const recommendationFilters = ref<{ genres: string[]; tags: string[] }>({
    genres: [],
    tags: [],
  })
  const recommendationFilterCounts = ref<RecommendationFilterCounts>({ genres: {}, tags: {} })
  const loadingRecommendationCounts = ref(false)
  const recommendationCountsCache = new Map<string, RecommendationFilterCounts>()
  const RECOMMENDATION_COUNTS_CACHE_LIMIT = 12

  const buildLookupMaps = (tables: LookupTables | null): LookupMaps | null => {
    if (!tables) return null
    return {
      genres: new Map(tables.genres.map((name, index) => [name, index])),
      tags: new Map(tables.tags.map((name, index) => [name, index])),
    }
  }

  const lookupMaps = computed(() => buildLookupMaps(opts.lookupTables()))

  const resolveBitmapIds = (names: string[], map: Map<string, number> | undefined): number[] => {
    if (!map) return []
    const ids: number[] = []
    names.forEach(name => {
      const id = map.get(name)
      if (id !== undefined) ids.push(id)
    })
    return ids
  }

  const hasEveryTerm = (values: Array<string | number>, required: Array<string | number>) => {
    if (required.length === 0) return true
    if (required.length === 1) return values.includes(required[0])
    if (values.length < 24) {
      return required.every(value => values.includes(value))
    }

    const valueSet = new Set(values)
    return required.every(value => valueSet.has(value))
  }

  const updateRecommendationCountsCache = (key: string, counts: RecommendationFilterCounts) => {
    if (recommendationCountsCache.has(key)) {
      recommendationCountsCache.delete(key)
    }
    recommendationCountsCache.set(key, counts)
    if (recommendationCountsCache.size > RECOMMENDATION_COUNTS_CACHE_LIMIT) {
      const oldestKey = recommendationCountsCache.keys().next().value
      if (oldestKey !== undefined) {
        recommendationCountsCache.delete(oldestKey)
      }
    }
  }

  // Compute recommendations from graph data
  const computeRecommendationsFromData = (
    data: {
      nodes: GraphNode[]
      links: GraphLink[]
      center: string | number
    } | null,
  ) => {
    if (!data) return []

    const nodeMap = new Map<string | number, GraphNode>()
    data.nodes.forEach(node => nodeMap.set(node.id, node))

    const animeStaffCount = new Map<
      string,
      {
        anilistId: string
        title: string
        staffCount: number
        coverImage?: string
        averageScore?: number | null
        format?: string | null
        seasonYear?: number | null
        categoryBreakdown: Record<string, number>
      }
    >()

    data.links.forEach(link => {
      const sourceId = typeof link.source === 'object' ? link.source.id : link.source
      const targetId = typeof link.target === 'object' ? link.target.id : link.target
      const sourceNode = nodeMap.get(sourceId)
      const targetNode = nodeMap.get(targetId)

      if (sourceNode?.type === 'staff' && targetNode?.type === 'anime') {
        if (targetNode.id !== data.center) {
          const category = link.category || 'other'
          const existing = animeStaffCount.get(targetNode.id as string)
          if (existing) {
            existing.staffCount++
            existing.categoryBreakdown[category] = (existing.categoryBreakdown[category] || 0) + 1
          } else {
            animeStaffCount.set(targetNode.id as string, {
              anilistId: stripNodePrefix(targetNode.id),
              title: targetNode.label,
              staffCount: 1,
              coverImage: targetNode.image,
              averageScore: targetNode.averageScore,
              format: targetNode.format,
              seasonYear: targetNode.seasonYear,
              categoryBreakdown: { [category]: 1 },
            })
          }
        }
      } else if (sourceNode?.type === 'category' && targetNode?.type === 'anime') {
        if (targetNode.id !== data.center) {
          const category = link.category || 'other'
          const staffCount = link.staffCount || 1
          const existing = animeStaffCount.get(targetNode.id as string)
          if (existing) {
            existing.staffCount += staffCount
            existing.categoryBreakdown[category] = (existing.categoryBreakdown[category] || 0) + staffCount
          } else {
            animeStaffCount.set(targetNode.id as string, {
              anilistId: stripNodePrefix(targetNode.id),
              title: targetNode.label,
              staffCount,
              coverImage: targetNode.image,
              averageScore: targetNode.averageScore,
              format: targetNode.format,
              seasonYear: targetNode.seasonYear,
              categoryBreakdown: { [category]: staffCount },
            })
          }
        }
      } else if (link.type === 'anime-anime' && sourceNode?.type === 'anime' && targetNode?.type === 'anime') {
        if (targetNode.id !== data.center) {
          const category = link.category || 'other'
          const staffCount = link.staffCount || 1
          const existing = animeStaffCount.get(targetNode.id as string)
          if (existing) {
            existing.staffCount += staffCount
            existing.categoryBreakdown[category] = (existing.categoryBreakdown[category] || 0) + staffCount
          } else {
            animeStaffCount.set(targetNode.id as string, {
              anilistId: stripNodePrefix(targetNode.id),
              title: targetNode.label,
              staffCount,
              coverImage: targetNode.image,
              averageScore: targetNode.averageScore,
              format: targetNode.format,
              seasonYear: targetNode.seasonYear,
              categoryBreakdown: { [category]: staffCount },
            })
          }
        }
      }
    })

    return Array.from(animeStaffCount.values()).sort((a, b) => {
      if (b.staffCount !== a.staffCount) return b.staffCount - a.staffCount
      const scoreA = a.averageScore ?? 0
      const scoreB = b.averageScore ?? 0
      if (scoreB !== scoreA) return scoreB - scoreA
      return a.title.localeCompare(b.title)
    })
  }

  const filteredRecommendations = computed(() => computeRecommendationsFromData(opts.filteredData()))

  const allRecommendations = computed(() => computeRecommendationsFromData(opts.graphData()))

  const selectedGenreIds = computed<Array<string | number>>(() => {
    const maps = lookupMaps.value
    return opts.useBitmaps() && maps
      ? resolveBitmapIds(recommendationFilters.value.genres, maps.genres)
      : recommendationFilters.value.genres
  })

  const selectedTagIds = computed<Array<string | number>>(() => {
    const maps = lookupMaps.value
    return opts.useBitmaps() && maps
      ? resolveBitmapIds(recommendationFilters.value.tags, maps.tags)
      : recommendationFilters.value.tags
  })

  const recommendations = computed(() => {
    if (recommendationMode.value === 'recommended') return recommendedAnime.value
    return recommendationMode.value === 'filtered' ? filteredRecommendations.value : allRecommendations.value
  })

  // Available genres/tags from graph anime nodes
  const availableGenres = computed(() => {
    if (!opts.filterMetadataLoaded() || opts.preGenreTagAnimeNodeIds().size === 0) return []

    const genreSet = new Set<string>()
    const lookupTables = opts.lookupTables()
    opts.preGenreTagAnimeNodeIds().forEach(animeId => {
      const animeMetadata = opts.graphAnimeMetadataMap().get(animeId)
      if (!animeMetadata) return

      if (opts.useBitmaps() && lookupTables) {
        const ids = animeMetadata.g || []
        ids.forEach((id: number) => {
          const name = lookupTables.genres[id]
          if (name) genreSet.add(name)
        })
      } else {
        const genres = animeMetadata.genres || []
        genres.forEach((g: string) => genreSet.add(g))
      }
    })

    let genres = Array.from(genreSet).sort()
    if (!opts.includeAdult()) {
      genres = genres.filter(g => !ADULT_GENRES.includes(g))
    }
    return genres
  })

  const availableTags = computed(() => {
    if (!opts.filterMetadataLoaded() || opts.preGenreTagAnimeNodeIds().size === 0) return []

    const tagCounts = new Map<string, number>()
    const lookupTables = opts.lookupTables()
    opts.preGenreTagAnimeNodeIds().forEach(animeId => {
      const animeMetadata = opts.graphAnimeMetadataMap().get(animeId)
      if (!animeMetadata) return

      if (opts.useBitmaps() && lookupTables) {
        const ids = animeMetadata.t || []
        ids.forEach((id: number) => {
          const name = lookupTables.tags[id]
          if (name) tagCounts.set(name, (tagCounts.get(name) || 0) + 1)
        })
      } else {
        const tags = animeMetadata.tags || []
        tags.forEach((t: string) => {
          tagCounts.set(t, (tagCounts.get(t) || 0) + 1)
        })
      }
    })

    return Array.from(tagCounts.entries())
      .sort((a, b) => b[1] - a[1])
      .map(([name]) => ({ name }))
  })

  // Filtered recommendations by genre/tag
  const filteredRecommendationsByGenreTags = computed(() => {
    const baseRecommendations =
      recommendationMode.value === 'filtered'
        ? filteredRecommendations.value
        : recommendationMode.value === 'all'
          ? allRecommendations.value
          : []

    if (recommendationFilters.value.genres.length === 0 && recommendationFilters.value.tags.length === 0) {
      return baseRecommendations
    }

    if (!opts.filterMetadataLoaded()) return baseRecommendations

    const metadataById = opts.graphAnimeMetadataMap()
    const genreIdsToCheck = selectedGenreIds.value
    const tagIdsToCheck = selectedTagIds.value

    return baseRecommendations.filter(rec => {
      const anime = metadataById.get(parseInt(rec.anilistId))
      if (!anime) return false

      const genres: Array<string | number> = opts.useBitmaps() ? anime.g || [] : anime.genres || []
      const tags: Array<string | number> = opts.useBitmaps() ? anime.t || [] : anime.tags || []
      return hasEveryTerm(genres, genreIdsToCheck) && hasEveryTerm(tags, tagIdsToCheck)
    })
  })

  const paginatedRecommendations = computed(() => {
    if (recommendationMode.value === 'recommended') return recommendedAnime.value
    const start = (currentPage.value - 1) * itemsPerPage.value
    const end = start + itemsPerPage.value
    return filteredRecommendationsByGenreTags.value.slice(start, end)
  })

  const totalPages = computed(() => {
    if (recommendationMode.value === 'recommended') return recommendedPagination.value.totalPages
    return Math.ceil(recommendations.value.length / itemsPerPage.value)
  })

  const hasRecommendations = computed(() => {
    if (recommendationMode.value === 'recommended') {
      return recommendedLoading.value || recommendedAnime.value.length > 0 || recommendedPagination.value.total > 0
    }
    return recommendations.value.length > 0
  })

  const getStaffByRole = (categoryBreakdown?: Record<string, number>) => {
    if (!categoryBreakdown) return undefined
    return Object.entries(categoryBreakdown)
      .filter(([_, count]) => count > 0)
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .map(([category, count]) => ({
        category,
        count,
        color: opts.categoryColors[category] || opts.categoryColors.other,
      }))
  }

  const getSortedCategories = (categoryBreakdown?: Record<string, number>) => {
    if (!categoryBreakdown) return []
    return Object.entries(categoryBreakdown)
      .filter(([_, count]) => count > 0)
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .map(([category, count]) => ({ category, count }))
  }

  const fetchRecommendedAnime = async (page: number = 1) => {
    const requestGeneration = ++recommendedRequestGeneration
    const requestAnimeId = opts.animeId()
    const fetchLimit = RECOMMENDED_PAGES_PER_FETCH * itemsPerPage.value
    const displayStartOffset = (page - 1) * itemsPerPage.value
    const targetFetchOffset = Math.floor(displayStartOffset / fetchLimit) * fetchLimit

    if (recommendedCacheOffset.value === targetFetchOffset && recommendedCache.value.length > 0) {
      const localIdx = displayStartOffset - targetFetchOffset
      if (localIdx < recommendedCache.value.length) {
        recommendedAnime.value = recommendedCache.value.slice(localIdx, localIdx + itemsPerPage.value)
        return
      }
    }

    const apiPage = targetFetchOffset / fetchLimit + 1
    if (recommendedCache.value.length === 0) {
      recommendedLoading.value = true
    }
    try {
      const response = await api<RecommendationApiResponse>(
        `/anime/${encodeURIComponent(requestAnimeId)}/recommendations`,
        { params: { page: String(apiPage), limit: String(fetchLimit) } },
      )

      if (requestGeneration !== recommendedRequestGeneration || requestAnimeId !== opts.animeId()) {
        return
      }

      if (response.success) {
        recommendedCache.value = response.data.recommendations
        recommendedCacheOffset.value = targetFetchOffset

        const localIdx = displayStartOffset - targetFetchOffset
        recommendedAnime.value = recommendedCache.value.slice(localIdx, localIdx + itemsPerPage.value)

        recommendedPagination.value = {
          page,
          limit: itemsPerPage.value,
          total: response.data.pagination.total,
          totalPages: Math.ceil(response.data.pagination.total / itemsPerPage.value),
          hasMore: displayStartOffset + itemsPerPage.value < response.data.pagination.total,
        }
      }
    } catch {
      if (requestGeneration !== recommendedRequestGeneration || requestAnimeId !== opts.animeId()) {
        return
      }
      recommendedAnime.value = []
      recommendedPagination.value = {
        page: 1,
        limit: itemsPerPage.value,
        total: 0,
        totalPages: 0,
        hasMore: false,
      }
    } finally {
      recommendedLoading.value = false
    }
  }

  const fetchRecommendationFilterCounts = async () => {
    if (!opts.filterMetadataLoaded()) {
      if (!opts.loadingFilterMetadata()) {
        await opts.loadFilterMetadata()
      } else {
        return
      }
    }

    const graphAnimeIds = opts.preGenreTagAnimeNodeIds()
    if (graphAnimeIds.size === 0) return
    if (!availableGenres.value.length && !availableTags.value.length) return

    const checkGenres = availableGenres.value || []
    const checkTags = availableTags.value.map(t => t.name) || []
    const graphAnimeIdList = Array.from(graphAnimeIds).sort((a, b) => a - b)
    const cacheKey = JSON.stringify({
      animeId: opts.animeId(),
      ids: graphAnimeIdList,
      selectedGenres: [...recommendationFilters.value.genres].sort(),
      selectedTags: [...recommendationFilters.value.tags].sort(),
      checkGenres,
      checkTags,
      includeAdult: opts.includeAdult(),
      useBitmaps: opts.useBitmaps(),
    })

    const cachedCounts = recommendationCountsCache.get(cacheKey)
    if (cachedCounts) {
      recommendationCountsCache.delete(cacheKey)
      recommendationCountsCache.set(cacheKey, cachedCounts)
      recommendationFilterCounts.value = cachedCounts
      return
    }

    loadingRecommendationCounts.value = true
    try {
      const metadata = opts.getFilteredMetadata(parseInt(opts.animeId()))
      const graphMetadata = metadata.filter(anime => graphAnimeIds.has(anime.id))

      const genreCounts: { [key: string]: number } = {}
      const tagCounts: { [key: string]: number } = {}
      checkGenres.forEach(g => (genreCounts[g] = 0))
      checkTags.forEach(t => (tagCounts[t] = 0))

      const maps = lookupMaps.value
      const filterGenreIds = selectedGenreIds.value
      const filterTagIds = selectedTagIds.value

      const checkGenreIds: Map<string, number> | null =
        opts.useBitmaps() && maps
          ? new Map(
              checkGenres
                .map(name => {
                  const id = maps.genres.get(name)
                  return id === undefined ? null : ([name, id] as const)
                })
                .filter((entry): entry is readonly [string, number] => entry !== null),
            )
          : null
      const checkTagIds: Map<string, number> | null =
        opts.useBitmaps() && maps
          ? new Map(
              checkTags
                .map(name => {
                  const id = maps.tags.get(name)
                  return id === undefined ? null : ([name, id] as const)
                })
                .filter((entry): entry is readonly [string, number] => entry !== null),
            )
          : null

      graphMetadata.forEach(anime => {
        const genres: Array<string | number> = opts.useBitmaps() ? anime.g || [] : anime.genres || []
        const tags: Array<string | number> = opts.useBitmaps() ? anime.t || [] : anime.tags || []
        const genreMatch = hasEveryTerm(genres, filterGenreIds)
        const tagMatch = hasEveryTerm(tags, filterTagIds)

        if (genreMatch && tagMatch) {
          checkGenres.forEach(genreName => {
            const id = checkGenreIds ? checkGenreIds.get(genreName)! : genreName
            if (genres.includes(id)) genreCounts[genreName]++
          })
          checkTags.forEach(tagName => {
            const id = checkTagIds ? checkTagIds.get(tagName)! : tagName
            if (tags.includes(id)) tagCounts[tagName]++
          })
        }
      })

      const computedCounts = {
        genres: genreCounts,
        tags: tagCounts,
      }
      recommendationFilterCounts.value = computedCounts
      updateRecommendationCountsCache(cacheKey, computedCounts)
    } catch (error) {
      console.error('Error computing filter counts:', error)
    } finally {
      loadingRecommendationCounts.value = false
    }
  }

  const addGenreFilter = (genre: string) => {
    if (!recommendationFilters.value.genres.includes(genre)) {
      recommendationFilters.value.genres.push(genre)
    }
  }

  const removeGenreFilter = (genre: string) => {
    recommendationFilters.value.genres = recommendationFilters.value.genres.filter(g => g !== genre)
  }

  const addTagFilter = (tag: string) => {
    if (!recommendationFilters.value.tags.includes(tag)) {
      recommendationFilters.value.tags.push(tag)
    }
  }

  const removeTagFilter = (tag: string) => {
    recommendationFilters.value.tags = recommendationFilters.value.tags.filter(t => t !== tag)
  }

  const clearRecommendationFilters = () => {
    recommendationFilters.value.genres = []
    recommendationFilters.value.tags = []
  }

  const hasRecommendationFilters = computed(() => {
    return recommendationFilters.value.genres.length > 0 || recommendationFilters.value.tags.length > 0
  })

  // Internal watchers
  watch(recommendations, () => {
    if (recommendationMode.value !== 'recommended') {
      currentPage.value = 1
    }
  })

  watch(
    recommendationMode,
    newMode => {
      currentPage.value = 1
      if (newMode === 'recommended') {
        recommendedCache.value = []
        recommendedCacheOffset.value = -1
        fetchRecommendedAnime(1)
      }
      if (newMode !== 'recommended') {
        nextTick(() => {
          fetchRecommendationFilterCounts()
        })
      }
    },
    { immediate: true },
  )

  watch(currentPage, newPage => {
    if (recommendationMode.value === 'recommended') {
      fetchRecommendedAnime(newPage)
    }
  })

  // Reset on anime change
  const resetState = () => {
    recommendedRequestGeneration++
    recommendedLoading.value = false
    recommendedAnime.value = []
    recommendedCache.value = []
    recommendedCacheOffset.value = -1
    recommendationFilterCounts.value = { genres: {}, tags: {} }
    loadingRecommendationCounts.value = false
    recommendationCountsCache.clear()
    recommendedPagination.value = {
      page: 1,
      limit: 12,
      total: 0,
      totalPages: 0,
      hasMore: false,
    }
    recommendationFilters.value = { genres: [], tags: [] }
    currentPage.value = 1
  }

  return {
    // State
    recommendationMode,
    currentPage,
    itemsPerPage,
    recommendedAnime,
    recommendedLoading,
    recommendedPagination,
    recommendationFilters,
    recommendationFilterCounts,
    loadingRecommendationCounts,

    // Computed
    filteredRecommendations,
    allRecommendations,
    recommendations,
    filteredRecommendationsByGenreTags,
    paginatedRecommendations,
    totalPages,
    hasRecommendations,
    hasRecommendationFilters,
    availableGenres,
    availableTags,

    // Methods
    computeRecommendationsFromData,
    getStaffByRole,
    getSortedCategories,
    fetchRecommendedAnime,
    fetchRecommendationFilterCounts,
    addGenreFilter,
    removeGenreFilter,
    addTagFilter,
    removeTagFilter,
    clearRecommendationFilters,
    resetState,
  }
}
