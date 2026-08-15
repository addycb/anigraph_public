/**
 * Global composable for filter metadata
 * Loads once and caches across all pages
 * Supports both bitmap (integer IDs) and string formats
 */

import { ref, readonly } from 'vue'
import { api, type ApiResponse } from '@/utils/api'

// ── Types ──────────────────────────────────────────────

/** Anime metadata in bitmap format (compact integer IDs) */
interface BitmapAnimeMetadata {
  id: number
  tp?: string // media type (ANIME / MANGA)
  s?: number[] // studio IDs
  g?: number[] // genre IDs
  t?: number[] // tag IDs
}

/** Anime metadata in string format */
interface StringAnimeMetadata {
  id: number
  tp?: string
  studios?: string[]
  genres?: string[]
  tags?: string[]
}

type AnimeMetadata = BitmapAnimeMetadata | StringAnimeMetadata

interface LookupTables {
  studios: string[]
  genres: string[]
  tags: string[]
}

interface FilterMetadataResponse extends ApiResponse<AnimeMetadata[]> {
  count: number
  cached?: boolean
  useBitmaps?: boolean
  lookups?: LookupTables
}

interface FilterCounts {
  studios: Record<string, number>
  genres: Record<string, number>
  tags: Record<string, number>
}

type TermKey = number | string

interface BitmapIndex {
  animeIndexById: Map<number, number>
  studios: Map<TermKey, Uint32Array>
  genres: Map<TermKey, Uint32Array>
  tags: Map<TermKey, Uint32Array>
  types: Map<string, Uint32Array>
  studioCounts: Map<TermKey, number>
  genreCounts: Map<TermKey, number>
  tagCounts: Map<TermKey, number>
  wordCount: number
}

interface LookupMaps {
  studios: Map<string, number>
  genres: Map<string, number>
  tags: Map<string, number>
}

// ── Global state — shared across all component instances ──

const filterMetadata = ref<AnimeMetadata[]>([])
const filterMetadataLoaded = ref(false)
const loadingFilterMetadata = ref(false)
const metadataError = ref<string | null>(null)
const useBitmaps = ref(false)
const lookupTables = ref<LookupTables | null>(null)
const lookupMaps = ref<LookupMaps | null>(null)
const bitmapIndex = ref<BitmapIndex | null>(null)

const popcount32 = (value: number): number => {
  let v = value >>> 0
  let count = 0
  while (v !== 0) {
    v &= v - 1
    count++
  }
  return count
}

const addToBitmap = (map: Map<TermKey, Uint32Array>, key: TermKey, bitIndex: number, wordCount: number) => {
  let bitmap = map.get(key)
  if (!bitmap) {
    bitmap = new Uint32Array(wordCount)
    map.set(key, bitmap)
  }
  bitmap[bitIndex >>> 5] |= 1 << (bitIndex & 31)
}

const buildLookupMaps = (tables: LookupTables | null): LookupMaps | null => {
  if (!tables) return null
  return {
    studios: new Map(tables.studios.map((name, index) => [name, index])),
    genres: new Map(tables.genres.map((name, index) => [name, index])),
    tags: new Map(tables.tags.map((name, index) => [name, index])),
  }
}

const countBitmapBits = (bitmap: Uint32Array): number => {
  let total = 0
  for (let i = 0; i < bitmap.length; i++) {
    total += popcount32(bitmap[i])
  }
  return total
}

const buildBitmapIndex = (data: AnimeMetadata[]): BitmapIndex => {
  const wordCount = Math.ceil(data.length / 32)
  const animeIndexById = new Map<number, number>()
  const studios = new Map<TermKey, Uint32Array>()
  const genres = new Map<TermKey, Uint32Array>()
  const tags = new Map<TermKey, Uint32Array>()
  const types = new Map<string, Uint32Array>()

  data.forEach((anime, animeIndex) => {
    animeIndexById.set(anime.id, animeIndex)

    const animeStudios = useBitmaps.value
      ? (anime as BitmapAnimeMetadata).s || []
      : (anime as StringAnimeMetadata).studios || []
    const animeGenres = useBitmaps.value
      ? (anime as BitmapAnimeMetadata).g || []
      : (anime as StringAnimeMetadata).genres || []
    const animeTags = useBitmaps.value
      ? (anime as BitmapAnimeMetadata).t || []
      : (anime as StringAnimeMetadata).tags || []

    animeStudios.forEach(value => addToBitmap(studios, value, animeIndex, wordCount))
    animeGenres.forEach(value => addToBitmap(genres, value, animeIndex, wordCount))
    animeTags.forEach(value => addToBitmap(tags, value, animeIndex, wordCount))

    const typeKey = anime.tp
    if (typeKey) {
      let bitmap = types.get(typeKey)
      if (!bitmap) {
        bitmap = new Uint32Array(wordCount)
        types.set(typeKey, bitmap)
      }
      bitmap[animeIndex >>> 5] |= 1 << (animeIndex & 31)
    }
  })

  const studioCounts = new Map<TermKey, number>()
  const genreCounts = new Map<TermKey, number>()
  const tagCounts = new Map<TermKey, number>()

  studios.forEach((bitmap, key) => studioCounts.set(key, countBitmapBits(bitmap)))
  genres.forEach((bitmap, key) => genreCounts.set(key, countBitmapBits(bitmap)))
  tags.forEach((bitmap, key) => tagCounts.set(key, countBitmapBits(bitmap)))

  return {
    animeIndexById,
    studios,
    genres,
    tags,
    types,
    studioCounts,
    genreCounts,
    tagCounts,
    wordCount,
  }
}

export const useFilterMetadata = () => {
  const loadFilterMetadata = async (force = false) => {
    if ((filterMetadataLoaded.value || loadingFilterMetadata.value) && !force) {
      return
    }

    loadingFilterMetadata.value = true
    metadataError.value = null

    try {
      const response = await api<FilterMetadataResponse>('/anime/filter-metadata')
      if (response.success) {
        filterMetadata.value = response.data
        useBitmaps.value = response.useBitmaps || false
        lookupTables.value = response.lookups || null
        lookupMaps.value = buildLookupMaps(response.lookups || null)
        bitmapIndex.value = buildBitmapIndex(response.data)
        filterMetadataLoaded.value = true
      }
    } catch (err: unknown) {
      const message = err instanceof Error ? err.message : 'Failed to load filter metadata'
      metadataError.value = message
    } finally {
      loadingFilterMetadata.value = false
    }
  }

  const getFilteredMetadata = (excludeAnimeId?: number) => {
    if (!filterMetadata.value) return []
    if (!excludeAnimeId) {
      return filterMetadata.value
    }
    return filterMetadata.value.filter(anime => anime.id !== excludeAnimeId)
  }

  /** Get the studio/genre/tag array from an anime metadata item, handling both formats */
  const getAnimeStudios = (anime: AnimeMetadata): (number | string)[] =>
    useBitmaps.value ? (anime as BitmapAnimeMetadata).s || [] : (anime as StringAnimeMetadata).studios || []

  const getAnimeGenres = (anime: AnimeMetadata): (number | string)[] =>
    useBitmaps.value ? (anime as BitmapAnimeMetadata).g || [] : (anime as StringAnimeMetadata).genres || []

  const getAnimeTags = (anime: AnimeMetadata): (number | string)[] =>
    useBitmaps.value ? (anime as BitmapAnimeMetadata).t || [] : (anime as StringAnimeMetadata).tags || []

  /** Resolve a display name to its bitmap ID (or pass through in string mode) */
  const resolveId = (name: string, table: string[]): number | string => {
    if (!useBitmaps.value) return name

    const maps = lookupMaps.value
    if (!maps || !lookupTables.value) return table.indexOf(name)

    if (table === lookupTables.value.studios) return maps.studios.get(name) ?? -1
    if (table === lookupTables.value.genres) return maps.genres.get(name) ?? -1
    if (table === lookupTables.value.tags) return maps.tags.get(name) ?? -1

    return table.indexOf(name)
  }

  const resolveIds = (names: string[], table: string[]): (number | string)[] => {
    if (!useBitmaps.value || !lookupTables.value) return names
    return names.map(name => resolveId(name, table)).filter(id => id !== -1)
  }

  const calculateFilterCounts = (
    currentFilters: { studios: string[]; genres: string[]; tags: string[] },
    checkStudios: string[],
    checkGenres: string[],
    checkTags: string[],
    excludeAnimeId?: number,
    typeFilter?: string,
  ): FilterCounts => {
    if (!filterMetadataLoaded.value) {
      return { studios: {}, genres: {}, tags: {} }
    }

    const indexes = bitmapIndex.value
    const counts: FilterCounts = {
      studios: {},
      genres: {},
      tags: {},
    }

    // Initialize all to 0
    checkStudios.forEach(s => (counts.studios[s] = 0))
    checkGenres.forEach(g => (counts.genres[g] = 0))
    checkTags.forEach(t => (counts.tags[t] = 0))

    const tables = lookupTables.value
    const currentStudioIds = resolveIds(currentFilters.studios, tables?.studios || [])
    const currentGenreIds = resolveIds(currentFilters.genres, tables?.genres || [])
    const currentTagIds = resolveIds(currentFilters.tags, tables?.tags || [])

    if (indexes) {
      const excludeIndex = excludeAnimeId ? indexes.animeIndexById.get(excludeAnimeId) : undefined
      const typeBitmap = typeFilter ? indexes.types.get(typeFilter) : undefined
      const typeFilterActive = !!typeFilter

      const buildCandidateBitmap = () => {
        const selectedTerms: Array<{ map: Map<TermKey, Uint32Array>; id: TermKey }> = []
        currentStudioIds.forEach(id => selectedTerms.push({ map: indexes.studios, id }))
        currentGenreIds.forEach(id => selectedTerms.push({ map: indexes.genres, id }))
        currentTagIds.forEach(id => selectedTerms.push({ map: indexes.tags, id }))

        if (selectedTerms.length === 0 && !typeFilterActive) return null

        let candidate: Uint32Array | null = null
        for (const { map, id } of selectedTerms) {
          const bitmap = map.get(id)
          if (!bitmap) {
            return new Uint32Array(indexes.wordCount)
          }

          if (!candidate) {
            candidate = bitmap.slice()
            continue
          }

          for (let i = 0; i < candidate.length; i++) {
            candidate[i] &= bitmap[i]
          }
        }

        if (typeFilterActive) {
          if (!typeBitmap) {
            return new Uint32Array(indexes.wordCount)
          }
          if (!candidate) {
            candidate = typeBitmap.slice()
          } else {
            for (let i = 0; i < candidate.length; i++) {
              candidate[i] &= typeBitmap[i]
            }
          }
        }

        if (candidate && excludeIndex !== undefined) {
          candidate[excludeIndex >>> 5] &= ~(1 << (excludeIndex & 31))
        }

        return candidate
      }

      const candidate = buildCandidateBitmap()

      const countMatches = (
        terms: string[],
        table: string[],
        bitmaps: Map<TermKey, Uint32Array>,
        baseCounts: Map<TermKey, number>,
        sink: Record<string, number>,
      ) => {
        terms.forEach(name => {
          const id = resolveId(name, table)
          if (id === -1) return

          const bitmap = bitmaps.get(id)
          if (!bitmap) return

          if (!candidate) {
            let total = baseCounts.get(id) || 0
            if (excludeIndex !== undefined) {
              const word = bitmap[excludeIndex >>> 5]
              if ((word & (1 << (excludeIndex & 31))) !== 0) {
                total--
              }
            }
            sink[name] = total
            return
          }

          let total = 0
          for (let i = 0; i < candidate.length; i++) {
            total += popcount32(candidate[i] & bitmap[i])
          }
          sink[name] = total
        })
      }

      countMatches(checkStudios, tables?.studios || [], indexes.studios, indexes.studioCounts, counts.studios)
      countMatches(checkGenres, tables?.genres || [], indexes.genres, indexes.genreCounts, counts.genres)
      countMatches(checkTags, tables?.tags || [], indexes.tags, indexes.tagCounts, counts.tags)

      return counts
    }

    // Pre-resolve check IDs once (avoid repeated indexOf in inner loop)
    const checkStudioIds = checkStudios
      .map(name => ({ name, id: resolveId(name, tables?.studios || []) }))
      .filter(e => e.id !== -1)
    const checkGenreIds = checkGenres
      .map(name => ({ name, id: resolveId(name, tables?.genres || []) }))
      .filter(e => e.id !== -1)
    const checkTagIds = checkTags
      .map(name => ({ name, id: resolveId(name, tables?.tags || []) }))
      .filter(e => e.id !== -1)

    // Convert current filter IDs to Sets for fast lookup
    const currentStudioSet = new Set(currentStudioIds)
    const currentGenreSet = new Set(currentGenreIds)
    const currentTagSet = new Set(currentTagIds)

    // Filtered path: only count anime that match current filters
    filterMetadata.value.forEach(anime => {
      if (excludeAnimeId && anime.id === excludeAnimeId) return
      if (typeFilter && anime.tp !== typeFilter) return

      const animeStudios = getAnimeStudios(anime)
      const animeGenres = getAnimeGenres(anime)
      const animeTags = getAnimeTags(anime)

      // Check if anime matches all current filters
      if (currentStudioSet.size > 0) {
        for (const id of currentStudioSet) {
          if (!animeStudios.includes(id)) return
        }
      }
      if (currentGenreSet.size > 0) {
        for (const id of currentGenreSet) {
          if (!animeGenres.includes(id)) return
        }
      }
      if (currentTagSet.size > 0) {
        for (const id of currentTagSet) {
          if (!animeTags.includes(id)) return
        }
      }

      // Count check items
      for (const { name, id } of checkStudioIds) {
        if (animeStudios.includes(id)) counts.studios[name]++
      }
      for (const { name, id } of checkGenreIds) {
        if (animeGenres.includes(id)) counts.genres[name]++
      }
      for (const { name, id } of checkTagIds) {
        if (animeTags.includes(id)) counts.tags[name]++
      }
    })

    return counts
  }

  return {
    filterMetadata: readonly(filterMetadata),
    filterMetadataLoaded: readonly(filterMetadataLoaded),
    loadingFilterMetadata: readonly(loadingFilterMetadata),
    metadataError: readonly(metadataError),
    useBitmaps: readonly(useBitmaps),
    lookupTables: readonly(lookupTables),
    loadFilterMetadata,
    getFilteredMetadata,
    calculateFilterCounts,
  }
}
