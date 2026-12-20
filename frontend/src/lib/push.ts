// Push notification PWA — subscribe/unsubscribe Web Push ke backend /api/v1/push.
// VAPID public key diambil dari server; payload push ditangani src/sw.ts.
import { api } from './api'

function urlBase64ToUint8Array(base64: string): Uint8Array {
  const pad = '='.repeat((4 - (base64.length % 4)) % 4)
  const raw = atob(base64.replace(/-/g, '+').replace(/_/g, '/') + pad)
  const out = new Uint8Array(raw.length)
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i)
  return out
}

export type PushState = 'loading' | 'unsupported' | 'denied' | 'subscribed' | 'not-subscribed'

export async function pushSupported(): Promise<boolean> {
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window
}

export async function pushStatus(): Promise<PushState> {
  if (!(await pushSupported())) return 'unsupported'
  if (Notification.permission === 'denied') return 'denied'
  try {
    const reg = await navigator.serviceWorker.ready
    const sub = await reg.pushManager.getSubscription()
    return sub ? 'subscribed' : 'not-subscribed'
  } catch {
    return 'not-subscribed'
  }
}

export async function subscribePush(): Promise<void> {
  const res = await api<Record<string, any>>('/push/vapid-key')
  const key = String(res.public_key ?? '')
  if (!key) throw new Error('VAPID key tidak tersedia dari server')
  const reg = await navigator.serviceWorker.ready
  const perm = await Notification.requestPermission()
  if (perm !== 'granted') throw new Error('Izin notifikasi ditolak')
  const sub = await reg.pushManager.subscribe({
    userVisibleOnly: true,
    applicationServerKey: urlBase64ToUint8Array(key) as BufferSource,
  })
  const j = sub.toJSON()
  await api('/push/subscribe', {
    method: 'POST',
    body: { endpoint: j.endpoint, keys: { p256dh: j.keys?.p256dh ?? '', auth: j.keys?.auth ?? '' }, ua: navigator.userAgent },
  })
}

export async function unsubscribePush(): Promise<void> {
  const reg = await navigator.serviceWorker.ready
  const sub = await reg.pushManager.getSubscription()
  if (sub) {
    await api('/push/unsubscribe', { method: 'POST', body: { endpoint: sub.endpoint } }).catch(() => {})
    await sub.unsubscribe().catch(() => {})
  }
}
