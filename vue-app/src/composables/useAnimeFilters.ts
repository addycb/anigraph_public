import { ref, computed, watch } from 'vue'
import type { LocationQuery } from 'vue-router'
import { useSettings } from '@/composables/useSettings'

// Param value types accepted by the `api` util's params serializer.
type ParamValue = string | number | boolean | string[]
type ParamRecord = Record<string, ParamValue>
// Router query values: undefined means "omit this key".
type QueryValue = string | number | undefined
type QueryRecord = Record<string, QueryValue>

export interface ToQueryOptions {
  // 'browse' emits the raw sort (including 'random'); 'search' adds `q` and omits 'random' sort.
  mode?: 'browse' | 'search'
  // The search query string, only used (and required) for mode === 'search'.
  query?: string
  // Keys to drop from the produced query (pages that don't sync every dimension).
  omit?: string[]
}

/**
 * Shared filter state + param/URL building for the server-query discovery pages
 * (home, top-rated, advanced search). Lifted verbatim from home.vue so the produced
 * request params and router query are byte-for-byte identical to the original page.
 *
 * The composable owns only the filter dimensions; pages layer their own
 * pagination / endpoint params (limit, offset, q, page, minStaff…) around the
 * builders below.
 */
export function useAnimeFilters() {
  const { includeAdult } = useSettings()

  // --- State refs ---
  const selectedEra = ref<string | null>(null)
  const customYearMin = ref<number | null>(null)
  const customYearMax = ref<number | null>(null)
  const selectedGenres = ref<string[]>([])
  const selectedTags = ref<string[]>([])
  const excludedGenres = ref<string[]>([])
  const excludedTags = ref<string[]>([])
  const selectedSeason = ref<string | null>(null)
  const scoreRange = ref<[number, number]>([0, 100])
  const episodesMin = ref<number | null>(null)
  const episodesMax = ref<number | null>(null)
  const currentSort = ref<string>('random')
  const sortOrder = ref<'asc' | 'desc'>('desc')
  const currentType = ref<string | null>(null) // null means all types
  const currentFormat = ref<string | null>(null)

  // Clearing the era preset also drops any custom year range (matches home/top-rated).
  watch(selectedEra, newEra => {
    if (newEra !== 'custom') {
      customYearMin.value = null
      customYearMax.value = null
    }
  })

  // Shared helper: era → eras/yearMin/yearMax. Mutates the supplied params object so
  // callers control key ordering. yearMin/yearMax are emitted as numbers (api stringifies).
  const applyEra = (params: ParamRecord) => {
    if (!selectedEra.value) return
    if (selectedEra.value === 'custom') {
      if (customYearMin.value) params.yearMin = customYearMin.value
      if (customYearMax.value) params.yearMax = customYearMax.value
    } else {
      params.eras = [selectedEra.value]
    }
  }

  /**
   * Filter params for the /anime/popular browse endpoint. Score/episode bounds are
   * stringified (matching home.fetchRandomAnime / top-rated.fetchTopRated). Genres and
   * tags are included. `type` is intentionally omitted — its rule differs per page
   * (home suppresses it in base mode, top-rated uses an 'all' sentinel), so callers add
   * it themselves before this. Callers prepend limit/offset/includeAdult/sort/order/type.
   */
  const buildPopularParams = (): ParamRecord => {
    const params: ParamRecord = {}
    if (currentFormat.value) params.format = currentFormat.value
    applyEra(params)
    if (selectedGenres.value.length > 0) params.genres = selectedGenres.value.join(',')
    if (selectedTags.value.length > 0) params.tags = selectedTags.value.join(',')
    if (excludedGenres.value.length > 0) params.excludeGenres = excludedGenres.value.join(',')
    if (excludedTags.value.length > 0) params.excludeTags = excludedTags.value.join(',')
    if (selectedSeason.value) params.season = selectedSeason.value
    if (scoreRange.value[0] !== 0) params.scoreMin = String(scoreRange.value[0])
    if (scoreRange.value[1] !== 100) params.scoreMax = String(scoreRange.value[1])
    if (episodesMin.value) params.episodesMin = String(episodesMin.value)
    if (episodesMax.value) params.episodesMax = String(episodesMax.value)
    return params
  }

  /**
   * Filter params for the /search/unified endpoint. Score/episode bounds stay numeric,
   * sort/order are only sent when sort is not 'random', and genres/tags are intentionally
   * NOT sent (matching home.searchAnime). `type` is omitted for the same reason as
   * buildPopularParams. Callers prepend q/limit/from/includeAdult/type.
   */
  const buildSearchParams = (): ParamRecord => {
    const params: ParamRecord = {}
    if (currentFormat.value) params.format = currentFormat.value
    applyEra(params)
    if (currentSort.value && currentSort.value !== 'random') {
      params.sort = currentSort.value
      params.order = sortOrder.value
    }
    if (selectedSeason.value) params.season = selectedSeason.value
    if (scoreRange.value[0] !== 0) params.scoreMin = scoreRange.value[0]
    if (scoreRange.value[1] !== 100) params.scoreMax = scoreRange.value[1]
    if (episodesMin.value) params.episodesMin = episodesMin.value
    if (episodesMax.value) params.episodesMax = episodesMax.value
    return params
  }

  /**
   * The router query shape. Key insertion order matches home.vue so shared/bookmarked
   * URLs are byte-for-byte identical. Returns a plain object (the page decides push vs
   * replace). `omit` drops keys a page doesn't sync.
   */
  const toQuery = (opts: ToQueryOptions = {}): QueryRecord => {
    const { mode = 'browse', query, omit } = opts
    const q: QueryRecord = {}
    if (mode === 'search') q.q = query
    q.sort =
      mode === 'search'
        ? currentSort.value && currentSort.value !== 'random'
          ? currentSort.value
          : undefined
        : currentSort.value || undefined
    q.order = sortOrder.value !== 'desc' ? sortOrder.value : undefined
    q.type = currentType.value || undefined
    q.format = currentFormat.value || undefined
    q.era = selectedEra.value || undefined
    q.yearMin = customYearMin.value || undefined
    q.yearMax = customYearMax.value || undefined
    q.genres = selectedGenres.value.length > 0 ? selectedGenres.value.join(',') : undefined
    q.tags = selectedTags.value.length > 0 ? selectedTags.value.join(',') : undefined
    q.excludeGenres = excludedGenres.value.length > 0 ? excludedGenres.value.join(',') : undefined
    q.excludeTags = excludedTags.value.length > 0 ? excludedTags.value.join(',') : undefined
    q.season = selectedSeason.value || undefined
    q.scoreMin = scoreRange.value[0] !== 0 ? scoreRange.value[0] : undefined
    q.scoreMax = scoreRange.value[1] !== 100 ? scoreRange.value[1] : undefined
    q.episodesMin = episodesMin.value || undefined
    q.episodesMax = episodesMax.value || undefined
    q.includeAdult = includeAdult.value ? 'true' : undefined
    if (omit) {
      for (const key of omit) delete q[key]
    }
    return q
  }

  /**
   * Restore every filter dimension from a route query, resetting absent keys to their
   * defaults (the watch-driven full-sync semantics from home.vue). Safe to call on mount
   * (refs start at defaults) and on route changes.
   *
   * `omit` makes the named query keys read as absent, so the corresponding ref falls back
   * to its default. Pages without UI for a dimension pass it here so a hand-crafted URL
   * can't inject a filter the page can neither display nor clear (matches top-rated, whose
   * original init read only type/format/era/year/genres/tags).
   */
  const restoreFromQuery = (query: LocationQuery, opts: { omit?: string[] } = {}) => {
    const omit = opts.omit
    const get = (key: string) => (omit?.includes(key) ? undefined : query[key])
    currentSort.value = (get('sort') as string) || 'random'
    sortOrder.value = (get('order') as 'asc' | 'desc') || 'desc'
    currentType.value = (get('type') as string) || null
    currentFormat.value = (get('format') as string) || null
    selectedEra.value = (get('era') as string) || null
    customYearMin.value = get('yearMin') ? parseInt(get('yearMin') as string) : null
    customYearMax.value = get('yearMax') ? parseInt(get('yearMax') as string) : null
    selectedGenres.value = get('genres') ? (get('genres') as string).split(',') : []
    selectedTags.value = get('tags') ? (get('tags') as string).split(',') : []
    excludedGenres.value = get('excludeGenres') ? (get('excludeGenres') as string).split(',') : []
    excludedTags.value = get('excludeTags') ? (get('excludeTags') as string).split(',') : []
    selectedSeason.value = (get('season') as string) || null
    scoreRange.value = [
      get('scoreMin') ? parseInt(get('scoreMin') as string) : 0,
      get('scoreMax') ? parseInt(get('scoreMax') as string) : 100,
    ]
    episodesMin.value = get('episodesMin') ? parseInt(get('episodesMin') as string) : null
    episodesMax.value = get('episodesMax') ? parseInt(get('episodesMax') as string) : null
  }

  // Whether any of the resettable filter dimensions is active. Mirrors home's
  // hasActiveFilters (sort/type/format are intentionally excluded).
  const hasActiveFilters = computed(
    () =>
      selectedEra.value !== null ||
      customYearMin.value !== null ||
      customYearMax.value !== null ||
      selectedGenres.value.length > 0 ||
      selectedTags.value.length > 0 ||
      excludedGenres.value.length > 0 ||
      excludedTags.value.length > 0 ||
      selectedSeason.value !== null ||
      scoreRange.value[0] !== 0 ||
      scoreRange.value[1] !== 100 ||
      episodesMin.value !== null ||
      episodesMax.value !== null,
  )

  // Reset the resettable filter dimensions (leaves sort/type/format untouched, like home).
  const clearAll = () => {
    selectedEra.value = null
    customYearMin.value = null
    customYearMax.value = null
    selectedGenres.value = []
    selectedTags.value = []
    excludedGenres.value = []
    excludedTags.value = []
    selectedSeason.value = null
    scoreRange.value = [0, 100]
    episodesMin.value = null
    episodesMax.value = null
  }

  return {
    selectedEra,
    customYearMin,
    customYearMax,
    selectedGenres,
    selectedTags,
    excludedGenres,
    excludedTags,
    selectedSeason,
    scoreRange,
    episodesMin,
    episodesMax,
    currentSort,
    sortOrder,
    currentType,
    currentFormat,
    buildPopularParams,
    buildSearchParams,
    toQuery,
    restoreFromQuery,
    hasActiveFilters,
    clearAll,
  }
}
