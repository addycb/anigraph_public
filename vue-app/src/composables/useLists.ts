/**
 * Composable for managing user lists with caching
 */

import { ref, computed } from 'vue'
import { api, type ApiResponse } from '@/utils/api'
import { useAuth } from '@/composables/useAuth'
import { useCsrf } from '@/composables/useCsrf'
import { usePersonalization } from '@/composables/usePersonalization'
import { useSettings } from '@/composables/useSettings'
import type { AnimeSummary } from '@/types/entities'

interface UserList {
  id: number
  userId: string
  name: string
  description?: string
  isPublic: boolean
  shareToken?: string
  listType?: string // 'custom' or 'favorites'
  createdAt: string
  updatedAt: string
  itemCount?: number
  items?: number[] // anime IDs
}

const userLists = ref<UserList[]>([])
const listsLoading = ref(false)
const listsLoaded = ref(false)
let fetchPromise: Promise<void> | null = null
let listsRequestGeneration = 0
let listItemsRequestGeneration = 0

// Module-level cache for list items (persists across navigations)
const listItems = ref<Record<number, AnimeSummary[]>>({})
const listItemsLoading = ref<Record<number, boolean>>({})

export const useLists = () => {
  const { isAuthenticated } = useAuth()
  const { csrfPost, csrfPatch, csrfDelete } = useCsrf()

  const clearCache = () => {
    listsRequestGeneration++
    listItemsRequestGeneration++
    fetchPromise = null
    userLists.value = []
    listsLoading.value = false
    listsLoaded.value = false
    listItems.value = {}
    listItemsLoading.value = {}
  }

  /**
   * Fetch and cache user's lists
   */
  const fetchLists = async (force = false, includeAdultOverride?: boolean) => {
    if (!isAuthenticated.value) {
      clearCache()
      return
    }

    // Don't refetch if already loaded unless forced
    if (listsLoaded.value && !force) {
      return
    }

    // If already fetching, return the existing promise to deduplicate calls
    if (fetchPromise && !force) {
      return fetchPromise
    }

    const doFetch = async () => {
      const requestGeneration = ++listsRequestGeneration
      listsLoading.value = true
      try {
        const { includeAdult } = useSettings()
        const showAdult = includeAdultOverride !== undefined ? includeAdultOverride : includeAdult.value

        const response = await api<ApiResponse<UserList[]>>('/user/lists', {
          params: {
            includeAdult: String(showAdult),
          },
        })

        if (
          requestGeneration === listsRequestGeneration &&
          isAuthenticated.value &&
          response.success &&
          response.data
        ) {
          userLists.value = response.data
          listsLoaded.value = true
        }
      } catch (error) {
        console.error('Error fetching lists:', error)
      } finally {
        if (requestGeneration === listsRequestGeneration) {
          listsLoading.value = false
          fetchPromise = null
        }
      }
    }

    fetchPromise = doFetch()
    return fetchPromise
  }

  /**
   * Create a new list
   * @throws Error with message if creation fails
   */
  const createList = async (name: string, description?: string, isPublic = false): Promise<UserList> => {
    const response = await csrfPost<ApiResponse<UserList>>('/api/user/lists', {
      name,
      description,
      isPublic,
    })

    if (response.success && response.data) {
      userLists.value.push(response.data)
      return response.data
    }
    throw new Error('Failed to create list')
  }

  /**
   * Update a list
   * @throws Error with message if update fails
   */
  const updateList = async (
    listId: number,
    updates: Partial<Pick<UserList, 'name' | 'description' | 'isPublic'>>,
  ): Promise<void> => {
    const response = await csrfPatch<ApiResponse<UserList>>(`/api/user/lists/${listId}`, updates)

    if (response.success && response.data) {
      const index = userLists.value.findIndex(l => l.id === listId)
      if (index !== -1) {
        userLists.value[index] = response.data
      }
      return
    }
    throw new Error('Failed to update list')
  }

  /**
   * Delete a list
   */
  const deleteList = async (listId: number): Promise<boolean> => {
    try {
      const response = await csrfDelete<ApiResponse<null>>(`/api/user/lists/${listId}`)

      if (response.success) {
        userLists.value = userLists.value.filter(l => l.id !== listId)
        return true
      }
      return false
    } catch (error) {
      console.error('Error deleting list:', error)
      return false
    }
  }

  /**
   * Check if an anime is in a specific list
   */
  const isInList = (listId: number, animeId: number | string): boolean => {
    const list = userLists.value.find(l => l.id === listId)
    if (!list || !list.items) return false
    const id = typeof animeId === 'string' ? parseInt(animeId) : animeId
    return list.items.includes(id)
  }

  /**
   * Get all lists that contain an anime
   */
  const getListsForAnime = (animeId: number | string): UserList[] => {
    const id = typeof animeId === 'string' ? parseInt(animeId) : animeId
    return userLists.value.filter(list => list.items?.includes(id) || false)
  }

  /**
   * Add anime to a list
   */
  const addToList = async (listId: number, animeId: number | string): Promise<boolean> => {
    const id = typeof animeId === 'string' ? parseInt(animeId) : animeId

    // Optimistic update
    const list = userLists.value.find(l => l.id === listId)
    if (list) {
      if (!list.items) list.items = []
      if (!list.items.includes(id)) {
        list.items.push(id)
        if (list.itemCount !== undefined) list.itemCount++
      }
    }

    try {
      const response = await csrfPost<ApiResponse<null>>(`/api/user/lists/${listId}/items`, {
        animeId: id,
      })

      if (response.success) {
        // Invalidate resolved items cache so next visit refetches with the new entry
        delete listItems.value[listId]
        // Favorites drive reranker eligibility — drop the cached answer.
        if (list?.listType === 'favorites') usePersonalization().invalidate()
      }

      return response.success
    } catch (error) {
      console.error('Error adding to list:', error)
      // Rollback
      if (list && list.items) {
        const index = list.items.indexOf(id)
        if (index !== -1) {
          list.items.splice(index, 1)
          if (list.itemCount !== undefined) list.itemCount--
        }
      }
      return false
    }
  }

  /**
   * Remove anime from a list
   */
  const removeFromList = async (listId: number, animeId: number | string): Promise<boolean> => {
    const id = typeof animeId === 'string' ? parseInt(animeId) : animeId

    // Optimistic update
    const list = userLists.value.find(l => l.id === listId)
    if (list && list.items) {
      const index = list.items.indexOf(id)
      if (index !== -1) {
        list.items.splice(index, 1)
        if (list.itemCount !== undefined) list.itemCount--
      }
    }

    // Also update the resolved items cache so views reading from it stay in sync
    const cachedItems = listItems.value[listId]
    let removedCachedEntry: { index: number; anime: AnimeSummary } | null = null
    if (cachedItems) {
      const cachedIndex = cachedItems.findIndex(a => Number(a.anilistId) === id)
      if (cachedIndex !== -1) {
        removedCachedEntry = { index: cachedIndex, anime: cachedItems[cachedIndex] }
        listItems.value[listId] = cachedItems.filter((_, i) => i !== cachedIndex)
      }
    }

    try {
      const response = await csrfDelete<ApiResponse<null>>(`/api/user/lists/${listId}/items`, {
        animeId: id,
      })

      // Favorites drive reranker eligibility — drop the cached answer.
      if (response.success && list?.listType === 'favorites') usePersonalization().invalidate()

      return response.success
    } catch (error) {
      console.error('Error removing from list:', error)
      // Rollback
      if (list) {
        if (!list.items) list.items = []
        if (!list.items.includes(id)) {
          list.items.push(id)
          if (list.itemCount !== undefined) list.itemCount++
        }
      }
      if (removedCachedEntry && listItems.value[listId]) {
        const restored = [...listItems.value[listId]]
        restored.splice(removedCachedEntry.index, 0, removedCachedEntry.anime)
        listItems.value[listId] = restored
      }
      return false
    }
  }

  /**
   * Toggle anime in a list
   */
  const toggleInList = async (listId: number, animeId: number | string): Promise<boolean> => {
    const inList = isInList(listId, animeId)
    return inList ? removeFromList(listId, animeId) : addToList(listId, animeId)
  }

  /**
   * Fetch items for a specific list, with session caching.
   * Skips fetch if items are already cached unless force is true.
   */
  const fetchListItems = async (listId: number, force = false) => {
    if (!force && listItems.value[listId] !== undefined) return

    const requestGeneration = listItemsRequestGeneration
    const { includeAdult } = useSettings()
    listItemsLoading.value[listId] = true
    try {
      const response = await api<ApiResponse<AnimeSummary[]>>(`/user/lists/${listId}/items`, {
        params: { includeAdult: includeAdult.value },
      })
      if (requestGeneration === listItemsRequestGeneration && isAuthenticated.value && response.success) {
        listItems.value[listId] = response.data
      }
    } catch (error) {
      console.error('Error fetching list items:', error)
    } finally {
      if (requestGeneration === listItemsRequestGeneration) {
        listItemsLoading.value[listId] = false
      }
    }
  }

  /**
   * Fetch favorites items using the dedicated endpoint, with session caching.
   */
  const fetchFavoriteItems = async (force = false) => {
    const favList = userLists.value.find(l => l.listType === 'favorites')
    if (!favList) return
    if (!force && listItems.value[favList.id] !== undefined) return

    const requestGeneration = listItemsRequestGeneration
    const { includeAdult } = useSettings()
    listItemsLoading.value[favList.id] = true
    try {
      const response = await api<ApiResponse<AnimeSummary[]>>('/user/favorites', {
        params: { includeAdult: includeAdult.value },
      })
      if (requestGeneration === listItemsRequestGeneration && isAuthenticated.value && response.success) {
        listItems.value[favList.id] = response.data
      }
    } catch (error) {
      console.error('Error fetching favorites:', error)
    } finally {
      if (requestGeneration === listItemsRequestGeneration) {
        listItemsLoading.value[favList.id] = false
      }
    }
  }

  return {
    userLists: computed(() => userLists.value),
    listsLoading: computed(() => listsLoading.value),
    listsLoaded: computed(() => listsLoaded.value),
    listItems,
    listItemsLoading,
    fetchLists,
    fetchListItems,
    fetchFavoriteItems,
    createList,
    updateList,
    deleteList,
    isInList,
    getListsForAnime,
    addToList,
    removeFromList,
    toggleInList,
    clearCache,
  }
}
