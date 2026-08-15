export function useMeasuredCollapse() {
  const ENTER_DURATION_MS = 360
  const LEAVE_DURATION_MS = 310

  function waitForTransition(el: HTMLElement, done: () => void, fallbackMs: number) {
    let finished = false

    const cleanup = () => {
      el.removeEventListener('transitionend', onEnd)
      window.clearTimeout(fallbackId)
    }

    const finish = () => {
      if (finished) return
      finished = true
      cleanup()
      done()
    }

    const onEnd = (event: Event) => {
      if (event.target === el) {
        finish()
      }
    }

    const fallbackId = window.setTimeout(finish, fallbackMs)
    el.addEventListener('transitionend', onEnd)
  }

  function onExpandBeforeEnter(el: Element) {
    const s = (el as HTMLElement).style
    s.height = '0'
    s.opacity = '0'
    s.overflow = 'hidden'
  }

  function onExpandEnter(el: Element, done: () => void) {
    const h = el as HTMLElement
    h.style.transition = 'height 0.35s cubic-bezier(0.4,0,0.2,1), opacity 0.3s ease'
    h.style.overflow = 'hidden'
    h.style.willChange = 'height, opacity'
    requestAnimationFrame(() => {
      h.style.height = `${h.scrollHeight}px`
      h.style.opacity = '1'
      waitForTransition(h, done, ENTER_DURATION_MS)
    })
  }

  function onExpandAfterEnter(el: Element) {
    const s = (el as HTMLElement).style
    s.height = ''
    s.overflow = 'visible'
    s.transition = ''
    s.opacity = ''
    s.willChange = ''
  }

  function onExpandBeforeLeave(el: Element) {
    const h = el as HTMLElement
    h.style.height = `${h.scrollHeight}px`
    h.style.overflow = 'hidden'
  }

  function onExpandLeave(el: Element, done: () => void) {
    const h = el as HTMLElement
    void h.offsetHeight
    h.style.transition = 'height 0.3s cubic-bezier(0.4,0,0.2,1), opacity 0.25s ease'
    h.style.willChange = 'height, opacity'
    requestAnimationFrame(() => {
      h.style.height = '0'
      h.style.opacity = '0'
      waitForTransition(h, done, LEAVE_DURATION_MS)
    })
  }

  function onExpandAfterLeave(el: Element) {
    const s = (el as HTMLElement).style
    s.height = ''
    s.overflow = ''
    s.opacity = ''
    s.transition = ''
    s.willChange = ''
  }

  return {
    onExpandBeforeEnter,
    onExpandEnter,
    onExpandAfterEnter,
    onExpandBeforeLeave,
    onExpandLeave,
    onExpandAfterLeave,
  }
}
