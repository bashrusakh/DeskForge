const callbacks = new Map()
let resizeObserver = null
let languageObserver = null
let resizeFallback = null

const notifyAll = () => {
  for (const callback of callbacks.values()) callback()
}

const startObservers = () => {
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

const stopObserversIfIdle = () => {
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

export function isTextTruncated(element) {
  return Boolean(element) && element.scrollWidth > element.clientWidth + 1
}

export function observeTruncation(element, callback) {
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
