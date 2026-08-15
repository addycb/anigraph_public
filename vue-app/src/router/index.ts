import { createRouter, createWebHistory } from 'vue-router'
import { api } from '@/utils/api'
import { useNavProgress } from '@/composables/useNavProgress'

function prefetch(path: string, options?: Parameters<typeof api>[1]) {
  void api(path, options).catch(() => {
    // Ignore speculative prefetch failures; route components handle their own fetch state.
  })
}

function prefetchRouteData(path: string) {
  const animeMatch = path.match(/^\/anime\/([^/]+?)(?:\/[^/]+)?$/)
  if (animeMatch) {
    const id = encodeURIComponent(animeMatch[1])
    prefetch(`/anime/${id}`)
    prefetch(`/graph/${id}`)
    prefetch(`/anime/${id}/relations`)
    return
  }

  const studioMatch = path.match(/^\/studio\/([^/]+)$/)
  if (studioMatch) {
    prefetch(`/studio/${encodeURIComponent(studioMatch[1])}`, { params: { limit: '24' } })
    return
  }

  const staffMatch = path.match(/^\/staff\/([^/]+)$/)
  if (staffMatch) {
    prefetch(`/staff/${encodeURIComponent(staffMatch[1])}`, { params: { limit: '24' } })
    return
  }

  const franchiseMatch = path.match(/^\/franchise\/(.+)$/)
  if (franchiseMatch) {
    prefetch(`/franchise/${encodeURIComponent(franchiseMatch[1])}`)
    return
  }

  if (path === '/shelves') {
    prefetch('/clusters')
    return
  }

  const shelfMatch = path.match(/^\/shelves\/([^/]+)$/)
  if (shelfMatch) {
    prefetch(`/clusters/${encodeURIComponent(shelfMatch[1])}`)
    return
  }
}

// Paths we've already speculatively prefetched this session.
const prefetchedPaths = new Set<string>()

// Hover-triggered prefetch: warm both the API cache and the route's JS chunk.
// Safe to call repeatedly — dedupes internally.
export function prefetchRoute(path: string) {
  if (!path || prefetchedPaths.has(path)) return
  prefetchedPaths.add(path)

  prefetchRouteData(path)

  try {
    const resolved = router.resolve(path)
    for (const record of resolved.matched) {
      const comp = record.components?.default
      if (typeof comp === 'function') {
        void (comp as () => Promise<unknown>)().catch(() => {})
      }
    }
  } catch {
    // Ignore resolve errors — navigation will surface any real issue.
  }
}

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', component: () => import('@/pages/index.vue') },
    { path: '/home', component: () => import('@/pages/home.vue') },
    { path: '/overview', redirect: '/' },
    { path: '/top-rated', component: () => import('@/pages/top-rated.vue') },
    { path: '/new-productions', component: () => import('@/pages/new-productions.vue') },
    { path: '/just-added', component: () => import('@/pages/just-added.vue') },
    { path: '/anime/:id/:tab?', component: () => import('@/pages/anime/[id].vue') },
    { path: '/studio/:id', component: () => import('@/pages/studio/[id].vue') },
    { path: '/staff/:id', component: () => import('@/pages/staff/[id].vue') },
    { path: '/franchise/:id+', component: () => import('@/pages/franchise/[...id].vue') },
    { path: '/compare', component: () => import('@/pages/compare.vue') },
    { path: '/favorites', component: () => import('@/pages/favorites.vue') },
    { path: '/welcome', component: () => import('@/pages/welcome.vue') },
    { path: '/recommendations', component: () => import('@/pages/recommendations.vue') },
    { path: '/daily', component: () => import('@/pages/daily.vue') },
    { path: '/daily/:date', component: () => import('@/pages/daily.vue') },
    { path: '/shelves', component: () => import('@/pages/shelves/index.vue') },
    { path: '/shelves/:id', component: () => import('@/pages/shelves/[id].vue') },
    { path: '/taste-profile', component: () => import('@/pages/taste-profile.vue') },
    { path: '/lists/public', component: () => import('@/pages/lists/public.vue') },
    { path: '/lists/:token', component: () => import('@/pages/lists/[token].vue') },
    { path: '/search', component: () => import('@/pages/search/index.vue') },
    { path: '/search/advanced', redirect: '/home' },
    { path: '/advanced-search', redirect: '/home' },
    { path: '/login', component: () => import('@/pages/login.vue') },
    { path: '/settings', component: () => import('@/pages/settings.vue') },
    { path: '/tutorial', redirect: '/' },
    { path: '/privacy-policy', component: () => import('@/pages/privacy-policy.vue') },
    { path: '/terms-of-service', component: () => import('@/pages/terms-of-service.vue') },
    { path: '/:pathMatch(.*)*', component: () => import('@/pages/not-found.vue') },
  ],
  scrollBehavior(to, from, savedPosition) {
    if (savedPosition) return savedPosition
    if (to.path === from.path) return false
    // Let the page handle hash scrolling after async content loads
    if (to.hash) return false
    return { top: 0 }
  },
})

// Navigation progress bar — start the moment navigation begins (this fires before
// the lazy route chunk is fetched, so a click gives immediate feedback even when
// the chunk download stalls on a slow connection) and finish once it settles.
const navProgress = useNavProgress()
router.beforeEach(() => {
  navProgress.start()
})
router.afterEach(() => {
  navProgress.done()
})
router.onError(() => {
  navProgress.done()
})

// Prefetch data during route navigation so fetches start before component mounts.
// The api() cache deduplicates, so component onMounted calls get the in-flight promise.
router.beforeResolve(to => {
  if (to.path === '/compare' && typeof to.query.ids === 'string') {
    for (const id of to.query.ids.split(',').filter(Boolean).slice(0, 4)) {
      prefetch(`/anime/${encodeURIComponent(id)}`)
    }
    return
  }
  prefetchRouteData(to.path)
})

export default router
