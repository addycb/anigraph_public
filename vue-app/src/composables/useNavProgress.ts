import { ref } from 'vue'

// Global navigation progress state. Driven by the router guards (see router/index.ts).
// The bar is intentionally NOT shown the instant navigation starts — that flashes it
// on every nav, including the instant ones. Instead start() arms a short delay and the
// bar only appears if navigation is still in flight once it elapses. Fast navs (cached
// chunks, good connections) call done() first and the bar never shows; only slow/stalled
// connections cross the threshold and get the visual feedback.

const visible = ref(false)
const progress = ref(0)

// How long navigation must stay in flight before the bar appears. Anything that
// resolves faster than this is treated as "fast enough to need no feedback".
const SHOW_DELAY_MS = 250

let showTimer: ReturnType<typeof setTimeout> | null = null
let trickleTimer: ReturnType<typeof setInterval> | null = null
let doneTimer: ReturnType<typeof setTimeout> | null = null

// NProgress-style easing: fast early, crawls as it approaches the top so the bar
// never actually reaches 100% until navigation truly finishes.
function trickleAmount(n: number): number {
  if (n < 0.2) return 0.1
  if (n < 0.5) return 0.04
  if (n < 0.8) return 0.02
  if (n < 0.99) return 0.005
  return 0
}

function clearTimers() {
  if (showTimer) {
    clearTimeout(showTimer)
    showTimer = null
  }
  if (trickleTimer) {
    clearInterval(trickleTimer)
    trickleTimer = null
  }
  if (doneTimer) {
    clearTimeout(doneTimer)
    doneTimer = null
  }
}

function start() {
  clearTimers()
  // Arm the bar but don't reveal it yet — only show it if navigation is still
  // running after the delay (i.e. the connection is slow enough to warrant it).
  showTimer = setTimeout(() => {
    showTimer = null
    visible.value = true
    progress.value = 0.08
    trickleTimer = setInterval(() => {
      progress.value = Math.min(0.994, progress.value + trickleAmount(progress.value))
    }, 240)
  }, SHOW_DELAY_MS)
}

function done() {
  clearTimers()
  // Navigation finished before the bar ever appeared — nothing to animate out.
  if (!visible.value) return
  progress.value = 1
  // Let the fill animate to 100%, then fade the bar out and reset.
  doneTimer = setTimeout(() => {
    visible.value = false
    progress.value = 0
  }, 300)
}

export function useNavProgress() {
  return { visible, progress, start, done }
}
