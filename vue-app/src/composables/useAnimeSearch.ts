import { ref, computed, watch, shallowRef, nextTick, type ComputedRef } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, type ApiPagedResponse } from '~/utils/api'
import { useSettings } from '~/composables/useSettings'
import { useFilterMetadata } from '~/composables/useFilterMetadata'
import type { AnimeSummary, RankedTag, AnimeRelation, NamedItem } from '~/types/entities'

interface SearchResult extends AnimeSummary {}

interface SearchCounts {
  studios: Record<string, number>
  genres: Record<string, number>
  tags: Record<string, number>
}

type AdvancedSearchResponse = ApiPagedResponse<SearchResult>

interface FilterCountsResponse {
  success: boolean
  counts: SearchCounts
}

export function useAnimeSearch(
  anime: ComputedRef<AnimeSummary | null>,
  animeId: ComputedRef<string>,
  relations: ComputedRef<AnimeRelation[]>,
  topTags: ComputedRef<RankedTag[]>,
) {
  const route = useRoute()
  const router = useRouter()
  const { includeAdult } = useSettings()

  const {
    filterMetadataLoaded,
    loadingFilterMetadata,
    loadFilterMetadata,
    calculateFilterCounts: calculateFilterCountsFromComposable,
  } = useFilterMetadata()

  // State
  const searchFilters = ref<{ studios: string[]; genres: string[]; tags: string[] }>({
    studios: [],
    genres: [],
    tags: [],
  })
  const excludeRelatedWorks = ref(false)
  const searchResults = shallowRef<SearchResult[]>([])
  const searchLoading = ref(false)
  const searchTotal = ref(0)
  const searchPage = ref(1)
  const searchTotalPages = ref(0)
  const searchFilterCounts = ref<SearchCounts>({ studios: {}, genres: {}, tags: {} })
  const loadingSearchCounts = ref(false)
  const searchCountsLoaded = ref(false)
  const showAllSearchTags = ref(false)
  const advancedSearchOpen = ref<number | undefined>(0)

  // Client-side pagination cache
  const ITEMS_PER_PAGE = 12
  const PAGES_PER_FETCH = 8
  const searchResultsCache = shallowRef<SearchResult[]>([])
  const cachedStartPage = ref(0)
  const cachedEndPage = ref(0)
  let searchRequestToken = 0
  let countsRequestToken = 0

  // Computed
  const hasSearchFilters = computed(() => {
    return (
      searchFilters.value.studios.length > 0 ||
      searchFilters.value.genres.length > 0 ||
      searchFilters.value.tags.length > 0
    )
  })

  const relatedAnimeIds = computed(() => {
    if (!excludeRelatedWorks.value || relations.value.length === 0) return []
    return relations.value.map(rel => String(rel.anilistId))
  })

  const displayedSearchTags = computed(() => {
    if (showAllSearchTags.value) return topTags.value
    return topTags.value.slice(0, 10)
  })

  // Client-side filtering
  const calculateFilterCountsClientSide = (checkStudios: string[], checkGenres: string[], checkTags: string[]) => {
    return calculateFilterCountsFromComposable(
      searchFilters.value,
      checkStudios,
      checkGenres,
      checkTags,
      anime.value?.anilistId ? Number(anime.value.anilistId) : undefined,
      anime.value?.type ? anime.value.type.toUpperCase() : undefined,
    )
  }

  // Functions
  const addSearchFilter = (type: 'studio' | 'genre' | 'tag', value: string) => {
    if (!filterMetadataLoaded.value && !loadingFilterMetadata.value && !hasSearchFilters.value) {
      loadFilterMetadata()
    }

    if (type === 'studio' && !searchFilters.value.studios.includes(value)) {
      searchFilters.value = { ...searchFilters.value, studios: [...searchFilters.value.studios, value] }
    } else if (type === 'genre' && !searchFilters.value.genres.includes(value)) {
      searchFilters.value = { ...searchFilters.value, genres: [...searchFilters.value.genres, value] }
    } else if (type === 'tag' && !searchFilters.value.tags.includes(value)) {
      searchFilters.value = { ...searchFilters.value, tags: [...searchFilters.value.tags, value] }
    }

    searchResultsCache.value = []
    cachedStartPage.value = 0
    cachedEndPage.value = 0
    searchPage.value = 1
    performTabSearch()
  }

  const removeSearchFilter = (type: 'studio' | 'genre' | 'tag', value: string) => {
    if (type === 'studio') {
      searchFilters.value = { ...searchFilters.value, studios: searchFilters.value.studios.filter(s => s !== value) }
    } else if (type === 'genre') {
      searchFilters.value = { ...searchFilters.value, genres: searchFilters.value.genres.filter(g => g !== value) }
    } else if (type === 'tag') {
      searchFilters.value = { ...searchFilters.value, tags: searchFilters.value.tags.filter(t => t !== value) }
    }

    searchResultsCache.value = []
    cachedStartPage.value = 0
    cachedEndPage.value = 0
    searchPage.value = 1
    performTabSearch()
  }

  const clearSearchFilters = () => {
    searchFilters.value.studios = []
    searchFilters.value.genres = []
    searchFilters.value.tags = []
    excludeRelatedWorks.value = false
    searchResults.value = []
    searchTotal.value = 0
    searchTotalPages.value = 0
    searchPage.value = 1
    searchResultsCache.value = []
    cachedStartPage.value = 0
    cachedEndPage.value = 0

    router.replace({ path: route.path, query: {} })
  }

  const fetchSearchFilterCounts = async (force = false, onlyVisible = true, showLoading = true) => {
    const requestToken = ++countsRequestToken
    if (!anime.value) return

    if (searchCountsLoaded.value && !force) return

    if (showLoading) {
      loadingSearchCounts.value = true
    }
    try {
      const checkStudios =
        anime.value.studios?.filter((s): s is NamedItem => typeof s === 'object' && !!s?.name).map(s => s.name) || []
      const checkGenres = anime.value.genres || []

      let checkTags = anime.value.tags?.filter(t => !!t.name).map(t => t.name) || []
      if (onlyVisible && !showAllSearchTags.value) {
        checkTags = checkTags.slice(0, 10)
      }

      if (checkStudios.length === 0 && checkGenres.length === 0 && checkTags.length === 0) return

      if (hasSearchFilters.value || filterMetadataLoaded.value) {
        if (loadingFilterMetadata.value && !filterMetadataLoaded.value) {
          await new Promise<void>(resolve => {
            const unwatch = watch(filterMetadataLoaded, loaded => {
              if (loaded) {
                unwatch()
                resolve()
              }
            })
            if (filterMetadataLoaded.value) {
              unwatch()
              resolve()
            }
          })
        }

        const counts = calculateFilterCountsClientSide(checkStudios, checkGenres, checkTags)
        if (requestToken !== countsRequestToken) return
        searchFilterCounts.value = {
          studios: { ...searchFilterCounts.value.studios, ...counts.studios },
          genres: { ...searchFilterCounts.value.genres, ...counts.genres },
          tags: { ...searchFilterCounts.value.tags, ...counts.tags },
        }
        searchCountsLoaded.value = true
      } else {
        const params: Record<string, string | number | boolean> = {
          currentStudios: searchFilters.value.studios.join(','),
          currentGenres: searchFilters.value.genres.join(','),
          currentTags: searchFilters.value.tags.join(','),
          checkStudios: checkStudios.join(','),
          checkGenres: checkGenres.join(','),
          checkTags: checkTags.join(','),
          excludeAnimeId: anime.value.anilistId,
        }
        if (anime.value.type) {
          params.type = anime.value.type.toLowerCase()
        }

        Object.keys(params).forEach(key => {
          if (!params[key]) delete params[key]
        })

        const response = await api<FilterCountsResponse>('/anime/filter-counts', { params })

        if (requestToken !== countsRequestToken) return

        if (response.success) {
          searchFilterCounts.value = {
            studios: { ...searchFilterCounts.value.studios, ...response.counts.studios },
            genres: { ...searchFilterCounts.value.genres, ...response.counts.genres },
            tags: { ...searchFilterCounts.value.tags, ...response.counts.tags },
          }
          searchCountsLoaded.value = true
        }
      }
    } catch (error) {
      if (requestToken !== countsRequestToken) return
      console.error('Error fetching search filter counts:', error)
    } finally {
      if (showLoading && requestToken === countsRequestToken) {
        loadingSearchCounts.value = false
      }
    }
  }

  const performTabSearch = async (recalculateCounts = true) => {
    const requestToken = ++searchRequestToken
    if (!hasSearchFilters.value) {
      countsRequestToken++
      searchResults.value = []
      searchTotal.value = 0
      searchTotalPages.value = 0
      searchResultsCache.value = []
      cachedStartPage.value = 0
      cachedEndPage.value = 0
      searchLoading.value = false
      return
    }

    if (
      searchPage.value >= cachedStartPage.value &&
      searchPage.value <= cachedEndPage.value &&
      searchResultsCache.value.length > 0
    ) {
      const startIndex = (searchPage.value - cachedStartPage.value) * ITEMS_PER_PAGE
      const endIndex = startIndex + ITEMS_PER_PAGE
      searchResults.value = searchResultsCache.value.slice(startIndex, endIndex)
      return
    }

    searchLoading.value = true

    if (!filterMetadataLoaded.value) {
      if (!loadingFilterMetadata.value) {
        await loadFilterMetadata()
      } else {
        await new Promise<void>(resolve => {
          const unwatch = watch(filterMetadataLoaded, loaded => {
            if (loaded) {
              unwatch()
              resolve()
            }
          })
          if (filterMetadataLoaded.value) {
            unwatch()
            resolve()
          }
        })
      }
    }

    // Run API search and count recalculation in parallel — they're independent
    const searchPromise = (async () => {
      try {
        const chunkIndex = Math.floor((searchPage.value - 1) / PAGES_PER_FETCH)
        const chunkStart = chunkIndex * PAGES_PER_FETCH + 1
        const itemsToFetch = PAGES_PER_FETCH * ITEMS_PER_PAGE
        const apiPage = chunkIndex + 1

        const params: Record<string, string | number | boolean> = {
          page: apiPage,
          limit: itemsToFetch,
          includeAdult: includeAdult.value,
        }
        if (anime.value?.anilistId !== undefined) {
          params.excludeAnimeId = anime.value.anilistId
        }
        if (anime.value?.type) {
          params.type = anime.value.type.toLowerCase()
        }

        if (excludeRelatedWorks.value) {
          if (relatedAnimeIds.value.length > 0) {
            params.excludeRelatedAnilistIds = relatedAnimeIds.value.join(',')
          }
          if (anime.value?.franchise?.id) {
            params.excludeFranchiseId = anime.value.franchise.id
          }
        }

        if (searchFilters.value.studios.length > 0) {
          params.studios = searchFilters.value.studios.join(',')
        }
        if (searchFilters.value.genres.length > 0) {
          params.genres = searchFilters.value.genres.join(',')
        }
        if (searchFilters.value.tags.length > 0) {
          params.tags = searchFilters.value.tags.join(',')
        }

        const response = await api<AdvancedSearchResponse>('/anime/advanced-search', { params })

        if (requestToken !== searchRequestToken) {
          return
        }

        if (response.success) {
          searchResultsCache.value = response.data
          cachedStartPage.value = chunkStart
          const actualPages = Math.ceil(response.data.length / ITEMS_PER_PAGE)
          cachedEndPage.value = chunkStart + actualPages - 1
          searchTotal.value = response.total
          searchTotalPages.value = Math.ceil(response.total / ITEMS_PER_PAGE)

          const startIndex = (searchPage.value - cachedStartPage.value) * ITEMS_PER_PAGE
          const endIndex = startIndex + ITEMS_PER_PAGE
          searchResults.value = searchResultsCache.value.slice(startIndex, endIndex)
        }
      } catch (error) {
        if (requestToken !== searchRequestToken) {
          return
        }
        console.error('Tab search error:', error)
        searchResults.value = []
        searchTotal.value = 0
        searchTotalPages.value = 0
        searchResultsCache.value = []
        cachedStartPage.value = 0
        cachedEndPage.value = 0
      } finally {
        if (requestToken === searchRequestToken) {
          searchLoading.value = false
        }
      }
    })()

    const countsPromise = recalculateCounts ? fetchSearchFilterCounts(true, false) : Promise.resolve()

    await Promise.all([searchPromise, countsPromise])
  }

  // URL management
  const initializeFiltersFromURL = () => {
    const query = route.query

    if (!query.studios && !query.genres && !query.tags && !query.searchPage) return

    const studios = query.studios ? String(query.studios).split(',').filter(Boolean) : []
    const genres = query.genres ? String(query.genres).split(',').filter(Boolean) : []
    const tags = query.tags ? String(query.tags).split(',').filter(Boolean) : []
    const page = query.searchPage ? parseInt(String(query.searchPage)) : 1

    if (studios.length > 0 || genres.length > 0 || tags.length > 0) {
      searchResultsCache.value = []
      cachedStartPage.value = 0
      cachedEndPage.value = 0
      searchResults.value = []
      searchTotal.value = 0
      searchTotalPages.value = 0

      searchFilters.value.studios = studios
      searchFilters.value.genres = genres
      searchFilters.value.tags = tags
      searchPage.value = page

      advancedSearchOpen.value = 0

      const waitForAnimeAndSearch = async () => {
        if (anime.value && animeId.value) {
          await performTabSearch()
          return
        }

        await new Promise<void>(resolve => {
          const timeout = setTimeout(() => {
            unwatch()
            resolve()
          }, 5000)
          const unwatch = watch(anime, newAnime => {
            if (newAnime && animeId.value) {
              clearTimeout(timeout)
              unwatch()
              resolve()
            }
          })
        })

        if (anime.value && animeId.value) {
          await performTabSearch()
        }
      }

      waitForAnimeAndSearch()
    }
  }

  let updateURLTimer: ReturnType<typeof setTimeout> | null = null
  const cancelPendingURLUpdate = () => {
    if (!updateURLTimer) return
    clearTimeout(updateURLTimer)
    updateURLTimer = null
  }

  const updateURL = () => {
    cancelPendingURLUpdate()
    updateURLTimer = setTimeout(() => {
      updateURLTimer = null
      const query: Record<string, string | number> = {}

      if (searchFilters.value.studios.length > 0) {
        query.studios = searchFilters.value.studios.join(',')
      }
      if (searchFilters.value.genres.length > 0) {
        query.genres = searchFilters.value.genres.join(',')
      }
      if (searchFilters.value.tags.length > 0) {
        query.tags = searchFilters.value.tags.join(',')
      }
      if (searchPage.value > 1) {
        query.searchPage = searchPage.value
      }

      const hasFilters = Object.keys(query).length > 0
      const hasQueryParams = route.query.studios || route.query.genres || route.query.tags || route.query.searchPage

      if (hasFilters || hasQueryParams) {
        router.replace({ path: route.path, query })
      }
    }, 50)
  }

  // Watchers
  watch(animeId, () => {
    cancelPendingURLUpdate()
    searchRequestToken++
    countsRequestToken++
    searchFilters.value.studios = []
    searchFilters.value.genres = []
    searchFilters.value.tags = []
    excludeRelatedWorks.value = false
    searchResults.value = []
    searchTotal.value = 0
    searchTotalPages.value = 0
    searchPage.value = 1
    searchResultsCache.value = []
    cachedStartPage.value = 0
    cachedEndPage.value = 0
    searchFilterCounts.value = { studios: {}, genres: {}, tags: {} }
    searchCountsLoaded.value = false
    searchLoading.value = false
    loadingSearchCounts.value = false
  })

  watch(
    anime,
    async newAnime => {
      if (!newAnime) return

      if (!loadingFilterMetadata.value || filterMetadataLoaded.value || hasSearchFilters.value) {
        fetchSearchFilterCounts(false, false, false)
      } else {
        // A metadata load is in flight (App.vue preloads it at boot); the
        // filterMetadataLoaded watcher recounts client-side when it lands, so
        // fetching now would waste an /anime/filter-counts round trip on a
        // response the recount discards. If the load settles without success,
        // fall back to the server-computed counts.
        const targetAnimeId = animeId.value
        const unwatch = watch(loadingFilterMetadata, stillLoading => {
          if (stillLoading) return
          unwatch()
          if (!filterMetadataLoaded.value && animeId.value === targetAnimeId) {
            fetchSearchFilterCounts(false, false, false)
          }
        })
      }
      await loadFilterMetadata()
      nextTick(() => {
        initializeFiltersFromURL()
      })
    },
    { immediate: true },
  )

  watch(excludeRelatedWorks, () => {
    if (hasSearchFilters.value) {
      searchResultsCache.value = []
      cachedStartPage.value = 0
      cachedEndPage.value = 0
      searchPage.value = 1
      performTabSearch()
    }
  })

  watch(
    searchFilters,
    () => {
      if (anime.value) {
        updateURL()
      }
    },
    { deep: true },
  )

  watch(searchPage, () => {
    if (anime.value && hasSearchFilters.value) {
      updateURL()
    }
  })

  watch(showAllSearchTags, showAll => {
    if (!anime.value) return

    if (showAll) {
      requestAnimationFrame(() => {
        setTimeout(() => {
          fetchSearchFilterCounts(true, false, false)
        }, 0)
      })
    } else {
      const visibleTags = topTags.value.slice(0, 10).map(t => t.name)
      const newTagCounts: Record<string, number> = {}
      visibleTags.forEach((tag: string) => {
        if (searchFilterCounts.value.tags[tag] !== undefined) {
          newTagCounts[tag] = searchFilterCounts.value.tags[tag]
        }
      })
      searchFilterCounts.value.tags = newTagCounts
    }
  })

  watch(filterMetadataLoaded, isLoaded => {
    if (isLoaded && anime.value && !hasSearchFilters.value) {
      fetchSearchFilterCounts(true, false, true)
    }
  })

  return {
    searchFilters,
    excludeRelatedWorks,
    searchResults,
    searchLoading,
    searchTotal,
    searchPage,
    searchTotalPages,
    searchFilterCounts,
    loadingSearchCounts,
    searchCountsLoaded,
    showAllSearchTags,
    displayedSearchTags,
    hasSearchFilters,
    filterMetadataLoaded,
    loadingFilterMetadata,
    advancedSearchOpen,
    addSearchFilter,
    removeSearchFilter,
    clearSearchFilters,
    performTabSearch,
  }
}
