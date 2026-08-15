/**
 * Client-side filter + sort over an already-loaded AnimeSummary set, mirroring the
 * server-side semantics of /anime/popular (see backend/internal/api/anime/handlers.go).
 * Used by the favorites/lists page, whose items are a fixed client-held set rather
 * than a server query, to offer the same filter/sort dimensions as home/top-rated.
 */
import type { AnimeSummary } from '@/types/entities'

export interface AnimeFilterCriteria {
  format: string | null
  era: string | null
  yearMin: number | null
  yearMax: number | null
  genres: string[]
  tags: string[]
  excludeGenres: string[]
  excludeTags: string[]
  season: string | null
  scoreRange: [number, number]
  episodesMin: number | null
  episodesMax: number | null
}

// Era preset → year bounds (matches the server's eras→season_year mapping).
const inEra = (year: number | null, era: string): boolean => {
  if (year == null) return false
  switch (era) {
    case 'pre-1960':
      return year < 1960
    case '1960s-1980s':
      return year >= 1960 && year < 1990
    case '1990s-2000s':
      return year >= 1990 && year < 2010
    case '2010s':
      return year >= 2010 && year < 2020
    case '2020s':
      return year >= 2020
    default:
      return true
  }
}

export const matchesAnimeFilters = (a: AnimeSummary, f: AnimeFilterCriteria): boolean => {
  const year = a.seasonYear ?? null

  // Era / custom year range. An active bound also excludes null-year items (server parity).
  if (f.era === 'custom') {
    if (f.yearMin != null && (year == null || year < f.yearMin)) return false
    if (f.yearMax != null && (year == null || year > f.yearMax)) return false
  } else if (f.era) {
    if (!inEra(year, f.era)) return false
  }

  if (f.format && a.format !== f.format) return false
  if (f.season && a.season !== f.season) return false

  const genres = a.genres ?? []
  if (f.genres.length > 0 && !f.genres.every(g => genres.includes(g))) return false
  if (f.excludeGenres.length > 0 && f.excludeGenres.some(g => genres.includes(g))) return false

  const tags = a.tagNames ?? []
  if (f.tags.length > 0 && !f.tags.every(t => tags.includes(t))) return false
  if (f.excludeTags.length > 0 && f.excludeTags.some(t => tags.includes(t))) return false

  const [scoreMin, scoreMax] = f.scoreRange
  if (scoreMin !== 0 && (a.averageScore == null || a.averageScore < scoreMin)) return false
  if (scoreMax !== 100 && (a.averageScore == null || a.averageScore > scoreMax)) return false

  if (f.episodesMin != null && (a.episodes == null || a.episodes < f.episodesMin)) return false
  if (f.episodesMax != null && (a.episodes == null || a.episodes > f.episodesMax)) return false

  return true
}

const SEASON_RANK: Record<string, number> = { WINTER: 1, SPRING: 2, SUMMER: 3, FALL: 4 }

// Compare two nullable numbers with nulls always sorted last, regardless of direction.
const cmpNullsLast = (a: number | null, b: number | null, dir: number): number => {
  if (a == null && b == null) return 0
  if (a == null) return 1
  if (b == null) return -1
  return (a - b) * dir
}

export interface SortOptions {
  rerankOrder?: Map<number, number> | null
  randomOrder?: Map<number, number> | null
}

export const sortAnimeSummaries = (
  items: AnimeSummary[],
  sort: string,
  order: 'asc' | 'desc',
  opts: SortOptions = {},
): AnimeSummary[] => {
  const dir = order === 'asc' ? 1 : -1
  const arr = [...items]
  const MAX = Number.MAX_SAFE_INTEGER
  const num = (v: number | null | undefined): number | null => (v == null ? null : v)
  const seasonRank = (s: string | null | undefined): number | null => (s ? (SEASON_RANK[s] ?? null) : null)

  switch (sort) {
    case 'for-you': {
      const ro = opts.rerankOrder
      if (!ro) return arr
      return arr.sort((a, b) => (ro.get(Number(a.anilistId)) ?? MAX) - (ro.get(Number(b.anilistId)) ?? MAX))
    }
    case 'random': {
      const ro = opts.randomOrder
      if (!ro) return arr
      return arr.sort((a, b) => (ro.get(Number(a.anilistId)) ?? MAX) - (ro.get(Number(b.anilistId)) ?? MAX))
    }
    case 'score':
      // average_score (dir), popularity DESC tiebreak — both nulls-last.
      return arr.sort(
        (a, b) =>
          cmpNullsLast(num(a.averageScore), num(b.averageScore), dir) ||
          cmpNullsLast(num(a.popularity), num(b.popularity), -1),
      )
    case 'year':
      // season_year (dir), season (dir), popularity DESC — all nulls-last.
      return arr.sort(
        (a, b) =>
          cmpNullsLast(num(a.seasonYear), num(b.seasonYear), dir) ||
          cmpNullsLast(seasonRank(a.season), seasonRank(b.season), dir) ||
          cmpNullsLast(num(a.popularity), num(b.popularity), -1),
      )
    case 'title': {
      // Server inverts title: default (desc) shows A–Z.
      const titleDir = order === 'asc' ? -1 : 1
      return arr.sort((a, b) => (a.title ?? '').localeCompare(b.title ?? '') * titleDir)
    }
    default:
      return arr
  }
}
