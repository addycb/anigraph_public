/**
 * Composable for managing user favorites (which is now just a special list)
 * This wraps useLists to provide a favorites-specific API
 */

import { computed } from 'vue'
import { useLists } from '@/composables/useLists'

export const useFavorites = () => {
  const { userLists, fetchLists, listsLoading, listsLoaded, addToList, removeFromList } = useLists()

  /**
   * Get the favorites list (special list with listType='favorites')
   */
  const favoritesList = computed(() => {
    return userLists.value.find(list => list.listType === 'favorites')
  })

  /**
   * Set of favorited anime IDs for quick lookup
   */
  const favoritedAnimeIds = computed(() => {
    const list = favoritesList.value
    if (!list || !list.items) return new Set<number>()
    return new Set(list.items)
  })

  /**
   * Check if an anime is favorited
   */
  const isFavorited = (animeId: number | string): boolean => {
    const id = typeof animeId === 'string' ? parseInt(animeId) : animeId
    return favoritedAnimeIds.value.has(id)
  }

  /**
   * Resolve the favorites list, waiting for (or starting) the lists fetch if it
   * hasn't landed yet. A heart clicked right after page load must queue behind
   * the in-flight /user/lists request instead of silently no-oping — fetchLists
   * dedups to the pending promise, so this never double-fetches.
   */
  const resolveFavoritesList = async () => {
    if (!favoritesList.value) {
      await fetchLists()
    }
    const list = favoritesList.value
    if (!list) console.error('Favorites list not found')
    return list
  }

  /**
   * Add an anime to favorites
   */
  const addFavorite = async (animeId: number | string): Promise<boolean> => {
    const list = await resolveFavoritesList()
    if (!list) return false

    return await addToList(list.id, animeId)
  }

  /**
   * Remove an anime from favorites
   */
  const removeFavorite = async (animeId: number | string): Promise<boolean> => {
    const list = await resolveFavoritesList()
    if (!list) return false

    return await removeFromList(list.id, animeId)
  }

  /**
   * Toggle favorite status. Resolve the list before reading isFavorited: an
   * early click must decide add-vs-remove against real data, not the empty
   * pre-load cache (which would re-add an already-favorited anime).
   */
  const toggleFavorite = async (animeId: number | string): Promise<boolean> => {
    const list = await resolveFavoritesList()
    if (!list) return false
    const favorited = isFavorited(animeId)
    return favorited ? removeFromList(list.id, animeId) : addToList(list.id, animeId)
  }

  /**
   * Fetch favorites (delegates to fetchLists)
   */
  const fetchFavorites = async (force = false) => {
    await fetchLists(force)
  }

  /**
   * Clear favorites cache (delegates to lists)
   */
  const clearCache = () => {
    const { clearCache: clearListsCache } = useLists()
    clearListsCache()
  }

  return {
    favoritesList,
    favoritedAnimeIds,
    favoritesLoaded: listsLoaded,
    favoritesLoading: listsLoading,
    isFavorited,
    addFavorite,
    removeFavorite,
    toggleFavorite,
    fetchFavorites,
    clearCache,
  }
}
