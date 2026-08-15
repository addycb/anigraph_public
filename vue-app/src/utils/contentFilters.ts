/**
 * Filters adult content from a list of items based on user settings
 * Works with productions, filmography, or any items that have anime.isAdult
 */
export const ADULT_GENRES = ['Hentai', 'Ecchi']

export function filterAdultContent<T extends { anime?: { isAdult?: boolean | null } | null }>(
  items: T[],
  includeAdult: boolean,
): T[] {
  if (includeAdult) {
    return items
  }
  return items.filter(item => !item.anime?.isAdult)
}

export function filterAdultGenres(genres: string[] | undefined, includeAdult: boolean): string[] {
  if (!genres?.length) {
    return []
  }
  if (includeAdult) {
    return genres
  }
  return genres.filter(genre => !ADULT_GENRES.includes(genre))
}
