/**
 * Composable for managing sortable state (sort by, sort order)
 */
import { ref, type Ref } from 'vue'

export interface SortOption {
  value: string
  title: string
}

/**
 * Generic over the sort-by value type so callers can add extra options (e.g.
 * a personalized 'for-you' sort) while plain callers keep the 'year' | 'score'
 * defaults unchanged.
 */
export function useSortable<T extends string = 'year' | 'score'>(
  defaultSortBy: 'year' | 'score' = 'year',
  defaultSortOrder: 'asc' | 'desc' = 'desc',
) {
  const sortBy = ref<string>(defaultSortBy) as Ref<T>
  const sortOrder = ref<'asc' | 'desc'>(defaultSortOrder)

  const sortOptions: SortOption[] = [
    { value: 'year', title: 'Year' },
    { value: 'score', title: 'Score' },
  ]

  const toggleSortOrder = () => {
    sortOrder.value = sortOrder.value === 'desc' ? 'asc' : 'desc'
  }

  return {
    sortBy,
    sortOrder,
    sortOptions,
    toggleSortOrder,
  }
}
