type TruncationCallback = () => void

interface TruncationElement {
  scrollWidth: number
  clientWidth: number
}

const callbacks = new Map<Element, TruncationCallback>()
let resizeObserver: ResizeObserver | null = null
let languageObserver: MutationObserver | null = null
let resizeFallback: (() => void) | null = null

const notifyAll = (): void => {
  for (const callback of callbacks.values()) callback()
}

const startObservers = (): void => {
  if (!resizeObserver && typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(entries => {
      for (const entry of entries) {
        const callback = callbacks.get(entry.target)
        if (callback) callback()
      }
    })
  }
  if (!resizeObserver && typeof window !== 'undefined' && !resizeFallback) {
    resizeFallback = notifyAll
    window.addEventListener('resize', resizeFallback)
  }
  if (!languageObserver && typeof MutationObserver !== 'undefined' && typeof document !== 'undefined' && document.documentElement) {
    languageObserver = new MutationObserver(notifyAll)
    languageObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['lang'] })
  }
}

const stopObserversIfIdle = (): void => {
  if (callbacks.size) return
  if (resizeObserver) {
    resizeObserver.disconnect()
    resizeObserver = null
  }
  if (resizeFallback && typeof window !== 'undefined') {
    window.removeEventListener('resize', resizeFallback)
    resizeFallback = null
  }
  if (languageObserver) {
    languageObserver.disconnect()
    languageObserver = null
  }
}

export function isTextTruncated (element: TruncationElement | null | undefined): boolean {
  return Boolean(element) && element !== null && element !== undefined &&
    element.scrollWidth > element.clientWidth + 1
}

export function observeTruncation (element: Element | null | undefined, callback: TruncationCallback): () => void {
  if (!element || typeof callback !== 'function') return () => {}
  startObservers()
  callbacks.set(element, callback)
  resizeObserver?.observe(element)
  let active = true
  return () => {
    if (!active) return
    active = false
    if (callbacks.get(element) !== callback) return
    callbacks.delete(element)
    resizeObserver?.unobserve(element)
    stopObserversIfIdle()
  }
}
