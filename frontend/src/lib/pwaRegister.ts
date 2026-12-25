import { PWA_REOPEN_INSTRUCTION } from './pwaLifecycle.ts'

export type PWAUpdateController = {
  hasWaiting: () => boolean
  dispose: () => void
}

/** Mengamati worker waiting tanpa mengaktifkan, meng-claim, atau me-reload client.
 * Browser mengaktifkan update secara natural setelah seluruh client lama ditutup. */
export function createPWAUpdateController(options: {
  container: ServiceWorkerContainer
  registration: ServiceWorkerRegistration
  onNeedRefresh: () => void
}): PWAUpdateController {
  const { container, registration, onNeedRefresh } = options
  const onUpdateFound = () => {
    const worker = registration.installing
    if (!worker) return
    worker.addEventListener('statechange', () => {
      // First install (belum ada controller) bukan prompt update.
      if (worker.state === 'installed' && container.controller) onNeedRefresh()
    })
  }
  registration.addEventListener('updatefound', onUpdateFound)
  if (registration.waiting) onNeedRefresh()

  return {
    hasWaiting: () => Boolean(registration.waiting),
    dispose() {
      registration.removeEventListener('updatefound', onUpdateFound)
    },
  }
}

let controllerPromise: Promise<PWAUpdateController> | null = null
let needsRefresh = false
const listeners = new Set<() => void>()

function emitNeedRefresh(): void {
  needsRefresh = true
  for (const listener of [...listeners]) listener()
}

async function getController(): Promise<PWAUpdateController> {
  if (!controllerPromise) {
    controllerPromise = (async () => {
      if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) {
        throw new Error('Service Worker tidak didukung browser ini.')
      }
      const registration = await navigator.serviceWorker.register(`${import.meta.env.BASE_URL}sw.js`)
      return createPWAUpdateController({
        container: navigator.serviceWorker,
        registration,
        onNeedRefresh: emitNeedRefresh,
      })
    })().catch(error => {
      controllerPromise = null
      throw error
    })
  }
  return await controllerPromise
}

/** StrictMode boleh subscribe dua kali; registration tetap single-flight. */
export function subscribePWAUpdates(listener: () => void): () => void {
  listeners.add(listener)
  if (needsRefresh) queueMicrotask(listener)
  void getController().catch(() => { /* aplikasi tetap jalan tanpa PWA update prompt */ })
  return () => { listeners.delete(listener) }
}

/** Recheck hanya untuk panduan pengguna. Tidak ada postMessage, skip-waiting,
 * claim, controllerchange reload, atau klaim bahwa update sudah selesai. */
export async function preparePWAUpdateReopen(
  beforeReopen?: () => Promise<void>,
  controllerOverride?: PWAUpdateController,
): Promise<string> {
  const controller = controllerOverride ?? await getController()
  if (!controller.hasWaiting()) {
    throw new Error('Versi baru tidak lagi menunggu. Muat ulang manual untuk memeriksa update.')
  }
  await beforeReopen?.()
  if (!controller.hasWaiting()) {
    throw new Error('Versi baru tidak lagi menunggu. Muat ulang manual untuk memeriksa update.')
  }
  return PWA_REOPEN_INSTRUCTION
}
