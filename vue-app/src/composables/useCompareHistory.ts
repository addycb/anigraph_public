export interface CompareHistoryEntry {
  ids: (string | number)[]
  titles: string[]
  covers: (string | undefined)[]
  timestamp: number
}

const STORAGE_KEY = 'anigraph_compare_history'
const MAX_HISTORY = 6

export const useCompareHistory = () => {
  const getHistory = (): CompareHistoryEntry[] => {
    try {
      const stored = localStorage.getItem(STORAGE_KEY)
      if (!stored) return []
      const parsed = JSON.parse(stored)
      return Array.isArray(parsed) ? parsed : []
    } catch {
      return []
    }
  }

  const keyFor = (ids: (string | number)[]) => [...ids].map(String).sort().join(',')

  const saveComparison = (entry: Omit<CompareHistoryEntry, 'timestamp'>) => {
    if (entry.ids.length < 2) return
    try {
      const existing = getHistory()
      const k = keyFor(entry.ids)
      const filtered = existing.filter(e => keyFor(e.ids) !== k)
      const next = [{ ...entry, timestamp: Date.now() }, ...filtered].slice(0, MAX_HISTORY)
      localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    } catch (error) {
      console.error('Failed to save compare history:', error)
    }
  }

  const removeComparison = (ids: (string | number)[]) => {
    try {
      const existing = getHistory()
      const k = keyFor(ids)
      const filtered = existing.filter(e => keyFor(e.ids) !== k)
      localStorage.setItem(STORAGE_KEY, JSON.stringify(filtered))
    } catch (error) {
      console.error('Failed to remove compare history entry:', error)
    }
  }

  const clearHistory = () => {
    try {
      localStorage.removeItem(STORAGE_KEY)
    } catch (error) {
      console.error('Failed to clear compare history:', error)
    }
  }

  return { getHistory, saveComparison, removeComparison, clearHistory }
}
