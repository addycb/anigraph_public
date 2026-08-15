/**
 * Format anime season for display
 * Converts UPPER_CASE to Title Case
 */
export function formatSeason(season: string | null | undefined): string {
  if (!season) return ''

  const seasonMap: Record<string, string> = {
    WINTER: 'Winter',
    SPRING: 'Spring',
    SUMMER: 'Summer',
    FALL: 'Fall',
  }

  return seasonMap[season.toUpperCase()] || season
}

/**
 * Canonical format labels — the single source for user-facing format names.
 *
 * FORMAT_LABELS: singular register, for filter options and search subtitles
 * ("TV Series", "Light Novel"). FORMAT_LABELS_PLURAL: plural register, for
 * browse/category navigation ("Movies", "TV Shorts") — must stay in sync with
 * how the AppBar browse menu reads. formatAnimeFormat below stays the compact
 * per-item variant used in dense card metadata ("TV").
 */
export const FORMAT_LABELS: Record<string, string> = {
  TV: 'TV Series',
  MOVIE: 'Movie',
  OVA: 'OVA',
  ONA: 'ONA',
  SPECIAL: 'Special',
  TV_SHORT: 'TV Short',
  MUSIC: 'Music',
  MANGA: 'Manga',
  NOVEL: 'Light Novel',
  ONE_SHOT: 'One Shot',
}

export const FORMAT_LABELS_PLURAL: Record<string, string> = {
  TV: 'TV Series',
  MOVIE: 'Movies',
  OVA: 'OVA',
  ONA: 'ONA',
  SPECIAL: 'Specials',
  TV_SHORT: 'TV Shorts',
  MUSIC: 'Music',
  MANGA: 'Manga',
  NOVEL: 'Light Novels',
  ONE_SHOT: 'One Shots',
}

/**
 * Format anime format for display
 * Converts UPPER_CASE and SNAKE_CASE to human-readable format
 */
export function formatAnimeFormat(format: string | null | undefined): string {
  if (!format) return ''

  const formatMap: Record<string, string> = {
    TV: 'TV',
    TV_SHORT: 'TV Short',
    MOVIE: 'Movie',
    SPECIAL: 'Special',
    OVA: 'OVA',
    ONA: 'ONA',
    MUSIC: 'Music',
    MANGA: 'Manga',
    NOVEL: 'Novel',
    LIGHT_NOVEL: 'Light Novel',
    ONE_SHOT: 'One Shot',
  }

  return formatMap[format.toUpperCase()] || format
}

const MANGA_FORMATS = new Set(['MANGA', 'NOVEL', 'LIGHT_NOVEL', 'ONE_SHOT'])

export function isMangaFormat(format: string | null | undefined): boolean {
  if (!format) return false
  return MANGA_FORMATS.has(format.toUpperCase())
}

/**
 * Format season and year together
 * Always includes a space between season and year
 */
export function formatSeasonYear(season: string | null | undefined, year: number | null | undefined): string {
  const parts: string[] = []

  if (season) {
    parts.push(formatSeason(season))
  }

  if (year) {
    parts.push(String(year))
  }

  return parts.join(' ')
}

/**
 * Color for a 0-100 score, used by studio/staff timeline and trend charts.
 */
export function getScoreColor(score: number): string {
  if (score >= 75) return '#4caf50'
  if (score >= 60) return '#8bc34a'
  if (score >= 50) return '#ffc107'
  if (score >= 40) return '#ff9800'
  return '#f44336'
}
