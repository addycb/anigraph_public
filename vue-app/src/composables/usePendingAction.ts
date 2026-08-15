const STORAGE_KEY = 'anigraph_pending_action'

export interface PendingAction {
  type: 'favorite'
  animeId: number | string
}

export const usePendingAction = () => {
  const store = (action: PendingAction) => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(action))
  }

  const retrieve = (): PendingAction | null => {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return null
    try {
      return JSON.parse(raw) as PendingAction
    } catch {
      localStorage.removeItem(STORAGE_KEY)
      return null
    }
  }

  const clear = () => {
    localStorage.removeItem(STORAGE_KEY)
  }

  return { store, retrieve, clear }
}
