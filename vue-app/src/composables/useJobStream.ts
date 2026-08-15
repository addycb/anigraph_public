import { ref, onBeforeUnmount, watch, type Ref } from 'vue'
import { useAuth } from './useAuth'

export interface JobEvent {
  jobType: string
  status: 'pending' | 'running' | 'ready' | 'failed'
  error?: string
  scopeKey?: string
  ts: number
}

type JobCallback = (ev: JobEvent) => void

// Singleton SSE connection shared across all consumers.
let es: EventSource | null = null
let refCount = 0
const listeners = new Set<JobCallback>()
let reconnectTimer: ReturnType<typeof setTimeout> | null = null

function connect() {
  if (es) return

  es = new EventSource('/api/user/job-events')

  es.addEventListener('init', (e: MessageEvent) => {
    const events: JobEvent[] | null = JSON.parse(e.data)
    if (!events) return
    for (const ev of events) {
      for (const cb of listeners) cb(ev)
    }
  })

  es.addEventListener('job', (e: MessageEvent) => {
    const ev: JobEvent = JSON.parse(e.data)
    for (const cb of listeners) cb(ev)
  })

  es.onerror = () => {
    // EventSource auto-reconnects, but if it closes permanently, reconnect manually.
    if (es?.readyState === EventSource.CLOSED) {
      es = null
      if (refCount > 0 && !reconnectTimer) {
        reconnectTimer = setTimeout(() => {
          reconnectTimer = null
          if (refCount > 0) connect()
        }, 3000)
      }
    }
  }
}

function disconnect() {
  if (reconnectTimer) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
  if (es) {
    es.close()
    es = null
  }
}

function subscribe(cb: JobCallback) {
  listeners.add(cb)
  refCount++
  connect()
}

function unsubscribe(cb: JobCallback) {
  listeners.delete(cb)
  refCount--
  if (refCount <= 0) {
    refCount = 0
    disconnect()
  }
}

/**
 * Subscribe directly to the SSE job event stream. Returns an unsubscribe function.
 * The caller is responsible for filtering events by jobType/scopeKey.
 * Use this for ad-hoc subscriptions where the (jobType, scopeKey) pair is dynamic
 * (e.g. per-list operations). For static subscriptions, prefer `useJobStream`.
 */
export function subscribeJobEvents(cb: JobCallback): () => void {
  subscribe(cb)
  let active = true
  return () => {
    if (!active) return
    active = false
    unsubscribe(cb)
  }
}

/**
 * Subscribe to background job status events for a specific job type.
 * Returns reactive status/error refs and a `onReady` hook for triggering data refetch.
 */
export function useJobStream(jobType: string, scopeKey = '') {
  const { isAuthenticated } = useAuth()

  const status = ref<JobEvent['status'] | ''>('')
  const error = ref('')

  let readyCb: (() => void) | null = null

  const handler: JobCallback = ev => {
    if (ev.jobType !== jobType) return
    if ((ev.scopeKey || '') !== scopeKey) return

    status.value = ev.status
    error.value = ev.error || ''

    if (ev.status === 'ready' && readyCb) {
      readyCb()
    }
  }

  let subscribed = false
  const trySubscribe = () => {
    if (isAuthenticated.value && !subscribed) {
      subscribed = true
      subscribe(handler)
    }
  }
  const tryUnsubscribe = () => {
    if (subscribed) {
      subscribed = false
      unsubscribe(handler)
    }
  }

  // Subscribe once authenticated, unsubscribe if logged out.
  watch(
    isAuthenticated,
    auth => {
      if (auth) trySubscribe()
      else tryUnsubscribe()
    },
    { immediate: true },
  )

  onBeforeUnmount(() => {
    tryUnsubscribe()
  })

  return {
    /** Current job status from the SSE stream */
    jobStatus: status as Ref<JobEvent['status'] | ''>,
    /** Error message if the job failed */
    jobError: error,
    /** Register a callback that fires when the job completes successfully */
    onReady(cb: () => void) {
      readyCb = cb
    },
  }
}
