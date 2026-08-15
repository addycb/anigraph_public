import { ref, onMounted, onBeforeUnmount } from 'vue'

// Detects whether the device's primary input mechanism can hover.
// Unlike `(hover: none)`, `(hover: hover)` correctly identifies touch laptops
// (trackpad + touchscreen): the trackpad is the primary pointer, so hover works.
// Pure touch devices (phones, tablets without attached pointer) return false.
export const useHoverCapability = () => {
  const canHover = ref(typeof window !== 'undefined' ? window.matchMedia('(hover: hover)').matches : true)

  let mql: MediaQueryList | null = null
  const update = (e: MediaQueryListEvent | MediaQueryList) => {
    canHover.value = e.matches
  }

  onMounted(() => {
    if (typeof window === 'undefined') return
    mql = window.matchMedia('(hover: hover)')
    canHover.value = mql.matches
    mql.addEventListener('change', update)
  })

  onBeforeUnmount(() => {
    mql?.removeEventListener('change', update)
    mql = null
  })

  return { canHover }
}
