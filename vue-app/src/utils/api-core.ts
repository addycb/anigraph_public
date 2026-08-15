export interface ApiResponse<T> {
  success: boolean
  data: T
}

// Paged endpoints (e.g. /search/advanced): data plus pagination totals.
export interface ApiPagedResponse<T> extends ApiResponse<T[]> {
  total: number
  totalPages: number
}

// Unified-search endpoints: grouped results instead of a data field.
export interface ApiResultsResponse<T> {
  success: boolean
  results?: T
}

type ApiOptions = RequestInit & {
  params?: Record<string, string | number | boolean | string[]>
  // Override the default request timeout. Pass 0 to disable (for streaming/long-running endpoints).
  timeoutMs?: number
}

const API_BASE = import.meta.env.VITE_API_BASE || '/api'

// In-memory session cache for stable entity endpoints.
// Only caches per-entity GET requests that won't change during a session.
const cache = new Map<string, Promise<unknown>>()

// Patterns for cacheable paths: /anime/:id, /anime/:id/relations, /anime/:id/similar,
// /graph/:id, /staff/:id, /studio/:id, /franchise/:id, /anime/filter-metadata
const CACHEABLE =
  /^\/(anime\/[^/]+(\/relations|\/similar)?|graph\/[^/]+|staff\/[^/]+|studio\/[^/]+|franchise\/[^/]+|anime\/filter-metadata)$/

export function clearApiCache(pathPrefix?: string) {
  if (!pathPrefix) {
    cache.clear()
    return
  }
  for (const key of cache.keys()) {
    if (key.startsWith(pathPrefix)) cache.delete(key)
  }
}

export async function api<T = unknown>(path: string, options?: ApiOptions): Promise<T> {
  const url = new URL(API_BASE + path, window.location.origin)
  if (options?.params) {
    for (const [k, v] of Object.entries(options.params)) {
      url.searchParams.set(k, String(v))
    }
  }
  const { params: _, timeoutMs, ...fetchOptions } = (options || {}) as ApiOptions
  const method = (fetchOptions.method || 'GET').toUpperCase()
  const effectiveTimeout = timeoutMs ?? DEFAULT_TIMEOUT_MS

  if (method === 'GET' && !fetchOptions.body && CACHEABLE.test(path)) {
    const cacheKey = url.toString()
    const cached = cache.get(cacheKey)
    if (cached) return cached as Promise<T>

    const promise = doFetch<T>(url, fetchOptions, effectiveTimeout)
    cache.set(cacheKey, promise)
    promise.catch(() => cache.delete(cacheKey))
    return promise
  }

  return doFetch<T>(url, fetchOptions, effectiveTimeout)
}

const DEFAULT_TIMEOUT_MS = 30000

async function doFetch<T>(url: URL, fetchOptions: RequestInit, timeoutMs: number): Promise<T> {
  // Default timeout prevents hung requests from pinning loading state on poor networks.
  // Pass timeoutMs: 0 to disable (for streaming/long-running endpoints).
  // If the caller passed an AbortSignal, chain it so either can abort.
  const callerSignal = fetchOptions.signal
  const timeoutController = timeoutMs > 0 ? new AbortController() : null
  const timeoutId = timeoutController ? setTimeout(() => timeoutController.abort(), timeoutMs) : null

  const onCallerAbort = () => timeoutController?.abort()
  if (callerSignal && timeoutController) {
    if (callerSignal.aborted) timeoutController.abort()
    else callerSignal.addEventListener('abort', onCallerAbort, { once: true })
  }

  const signal = timeoutController?.signal ?? callerSignal ?? undefined

  let res
  try {
    res = await fetch(url.toString(), {
      ...fetchOptions,
      signal,
      headers: { 'Content-Type': 'application/json', ...fetchOptions?.headers },
    })
  } catch (err) {
    if (timeoutController?.signal.aborted && !callerSignal?.aborted) {
      throw new Error('Request timed out. Check your connection and try again.')
    }
    throw err
  } finally {
    if (timeoutId !== null) clearTimeout(timeoutId)
    if (callerSignal && timeoutController) callerSignal.removeEventListener('abort', onCallerAbort)
  }

  if (!res.ok) {
    const body = await res.text().catch(() => '')
    let message = ''
    try {
      const parsed = JSON.parse(body)
      message = parsed.message || parsed.error || ''
    } catch {
      // not JSON
    }
    if (!message) {
      message =
        res.status === 404
          ? 'Not found'
          : res.status === 429
            ? 'Too many requests — please try again shortly'
            : `Something went wrong (${res.status})`
    }
    throw new Error(message)
  }
  return res.json()
}
