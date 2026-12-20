// Service worker FlowCBT (injectManifest) — precache PWA + push notification.
// Dulu generateSW (workbox penuh), kini injectManifest supaya event 'push' &
// 'notificationclick' bisa ditangani manual. Konfigurasi precache & runtime
// caching sengaja sama dengan versi generateSW sebelumnya.
import { cleanupOutdatedCaches, createHandlerBoundToURL, precacheAndRoute } from 'workbox-precaching'
import { NavigationRoute, registerRoute } from 'workbox-routing'
import { NetworkFirst } from 'workbox-strategies'
import { ExpirationPlugin } from 'workbox-expiration'

declare const self: any

precacheAndRoute(self.__WB_MANIFEST)
cleanupOutdatedCaches()

// navigasi offline → app shell
registerRoute(new NavigationRoute(createHandlerBoundToURL('/index.html')))

// cache paket soal & API GET pengerjaan agar halaman ujian terbuka saat offline
registerRoute(
  ({ url }: { url: URL }) =>
    url.pathname.includes('/api/v1/student/exam-data/') || url.pathname.includes('/api/v1/attempts/'),
  new NetworkFirst({
    cacheName: 'flowcbt-attempt',
    plugins: [new ExpirationPlugin({ maxEntries: 30, maxAgeSeconds: 3600 })],
  }),
  'GET',
)

// ---- Web Push ----
self.addEventListener('push', (event: any) => {
  let d: { title?: string; body?: string; url?: string; tag?: string } = {}
  try { d = event.data ? event.data.json() : {} } catch { /* payload bukan JSON */ }
  event.waitUntil(
    self.registration.showNotification(d.title || 'FlowCBT', {
      body: d.body || '',
      icon: '/pwa-192.png',
      badge: '/pwa-192.png',
      tag: d.tag || 'flowcbt',
      data: { url: d.url || '/' },
    }),
  )
})

self.addEventListener('notificationclick', (event: any) => {
  event.notification.close()
  const url: string = event.notification.data?.url || '/'
  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((list: any[]) => {
      for (const c of list) {
        if ('focus' in c) {
          void c.navigate(url)
          return c.focus()
        }
      }
      return self.clients.openWindow(url)
    }),
  )
})
