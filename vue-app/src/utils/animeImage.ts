export interface AnimeImageSource {
  image?: string | null
  coverImage?: string | null
  coverImage_large?: string | null
  coverImage_extraLarge?: string | null
}

// Single source of truth for cover-art fallback priority (highest resolution first),
// so the same anime doesn't render at different quality on different surfaces.
export function resolveCoverImage(anime: AnimeImageSource, fallback = '/placeholder-anime.jpg'): string {
  return anime.coverImage_extraLarge || anime.coverImage_large || anime.coverImage || anime.image || fallback
}
