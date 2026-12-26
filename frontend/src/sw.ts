/// <reference lib="webworker" />
// Service worker Nilayku (injectManifest): precache shell statis + Web Push.
// API/grading/result/attempt TIDAK pernah di-runtime-cache. Paket soal untuk
// offline disimpan eksplisit di IndexedDB per akun, bukan CacheStorage bersama.
import { cleanupOutdatedCaches, createHandlerBoundToURL, precacheAndRoute } from 'workbox-precaching'
import { NavigationRoute, registerRoute } from 'workbox-routing'
import { NetworkOnly } from 'workbox-strategies'

declare const self: any

precacheAndRoute(self.__WB_MANIFEST)
// Lifecycle natural: tidak ada aktivasi/klaim paksa atau purge Cache API legacy.
// cleanupOutdatedCaches hanya mendaftarkan hook aktivasi Workbox; worker baru
// aktif setelah seluruh client lama ditutup, lalu precache usang boleh dibersihkan.
cleanupOutdatedCaches()

// Coordinated-deploy gate: worker versi lama yang masih mempunyai aktivasi paksa
// harus drained dan diuji old/new E2E. Lifecycle ini bukan klaim rolling deploy aman.

// Navigasi aplikasi boleh memakai shell offline, tetapi URL API tidak boleh
// jatuh ke index.html atau cache respons sensitif.
registerRoute(new NavigationRoute(createHandlerBoundToURL('/index.html'), {
  denylist: [/^\/api\//, /^\/api\/v1\//, /^\/downloads\//],
}))
registerRoute(
  ({ url }: { url: URL }) => url.pathname.startsWith('/api/') || url.pathname.startsWith('/downloads/'),
  new NetworkOnly(),
  'GET',
)

// ---- Web Push ----
self.addEventListener('push', (event: any) => {
  let d: { title?: string; body?: string; url?: string; tag?: string } = {}
  try { d = event.data ? event.data.json() : {} } catch { /* payload bukan JSON */ }
  event.waitUntil(
    self.registration.showNotification(d.title || 'Nilayku', {
      body: d.body || '',
      icon: '/pwa-192.png',
      badge: '/pwa-192.png',
      tag: d.tag || 'flowcbt',
      data: { url: d.url || '/s/login' },
    }),
  )
})

self.addEventListener('notificationclick', (event: any) => {
  event.notification.close()
  const requested: string = event.notification.data?.url || '/s/login'
  let url = '/s/login'
  try {
    const parsed = new URL(requested, self.location.origin)
    if (parsed.origin === self.location.origin) url = `${parsed.pathname}${parsed.search}${parsed.hash}`
  } catch { /* fallback login */ }
  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((list: any[]) => {
      for (const client of list) {
        if ('focus' in client) {
          void client.navigate(url)
          return client.focus()
        }
      }
      return self.clients.openWindow(url)
    }),
  )
})
