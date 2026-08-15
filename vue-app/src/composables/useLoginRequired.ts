import { ref } from 'vue'
import { usePendingAction, type PendingAction } from './usePendingAction'

const showLoginAlert = ref(false)
let dismissTimeout: ReturnType<typeof setTimeout> | null = null

// Held in memory until the user commits to logging in
let stagedAction: PendingAction | null = null

export const useLoginRequired = () => {
  const { store: persistAction } = usePendingAction()

  const requireLogin = (action?: PendingAction) => {
    stagedAction = action ?? null
    showLoginAlert.value = true
    if (dismissTimeout) clearTimeout(dismissTimeout)
    dismissTimeout = setTimeout(() => {
      showLoginAlert.value = false
      stagedAction = null
    }, 1400)
  }

  /** Call right before the OAuth redirect to persist the staged action */
  const commitPendingAction = () => {
    if (stagedAction) {
      persistAction(stagedAction)
      stagedAction = null
    }
  }

  return {
    showLoginAlert,
    requireLogin,
    commitPendingAction,
  }
}
