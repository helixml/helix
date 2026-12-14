const CHUNK_RELOAD_KEY = 'helix:chunk-reload'

interface PreloadErrorEvent extends Event {
  payload?: Error
}

let chunkReloadPending = false

export function isChunkLoadRecoveryPending() {
  return chunkReloadPending
}

export function createChunkLoadRecoveryHandler(
  storage: Storage,
  reload: () => void,
  markReloadPending: () => void = () => {},
): EventListener {
  let reloadStarted = false

  return (event) => {
    if (reloadStarted || event.type !== 'vite:preloadError') return

    const preloadEvent = event as PreloadErrorEvent
    const failureKey = preloadEvent.payload?.message
    if (!failureKey) return

    try {
      const stored = storage.getItem(CHUNK_RELOAD_KEY)
      const attempted = stored ? JSON.parse(stored) : []
      if (!Array.isArray(attempted)) return
      if (attempted.includes(failureKey)) return
      storage.setItem(CHUNK_RELOAD_KEY, JSON.stringify([...attempted, failureKey]))
    } catch {
      return
    }

    reloadStarted = true
    markReloadPending()
    event.preventDefault()
    reload()
  }
}

export function installChunkLoadRecovery() {
  let handler: EventListener
  try {
    handler = createChunkLoadRecoveryHandler(
      window.sessionStorage,
      () => window.location.reload(),
      () => {
        chunkReloadPending = true
      },
    )
  } catch {
    return
  }

  window.addEventListener('vite:preloadError', handler)
}
