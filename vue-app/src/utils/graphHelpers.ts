/** Strip "anime-" / "staff-" graph-node prefix to get the raw numeric ID. */
export const stripNodePrefix = (id: string | number): string => {
  const s = String(id)
  if (s.startsWith('anime-')) return s.slice(6)
  if (s.startsWith('staff-')) return s.slice(6)
  return s
}

/**
 * Rewrite an AniList CDN image URL to its /medium/ variant for graph nodes,
 * which render at ~40-60px and don't need the 100KB+ /large/ files.
 * Callers should fall back to the original URL on load error, since a few
 * images only exist at /large/.
 */
export const toMediumImageVariant = (url: string): string => {
  if (!url.includes('anilist.co/')) return url
  return url.replace('/large/', '/medium/')
}
