// Jembatan native Android FlowCBT. Browser/PWA tidak memiliki objek ini;
// semua status hanya boolean/alasan perangkat, tanpa koordinat atau daftar app.
export type NativeDeviceStatus = {
  app_version: string
  usage_access: boolean
  dnd_access: boolean
  location_permission: boolean
  gps_enabled: boolean
  bluetooth_enabled: boolean
  auto_rotate_enabled: boolean
  silent_or_vibrate: boolean
  root_detected: boolean
  mock_location: boolean
  ready?: boolean
}

type FlowCBTNativeBridge = {
  getDeviceStatus?: () => string | NativeDeviceStatus
  openDeviceCheck?: () => void
}

function asBool(value: unknown): boolean {
  return value === true || value === 'true' || value === 1
}

function normalizeStatus(raw: unknown): NativeDeviceStatus | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const d = raw as Record<string, unknown>
  return {
    app_version: String(d.app_version ?? '').slice(0, 64),
    usage_access: asBool(d.usage_access),
    dnd_access: asBool(d.dnd_access),
    location_permission: asBool(d.location_permission),
    gps_enabled: asBool(d.gps_enabled),
    bluetooth_enabled: asBool(d.bluetooth_enabled),
    auto_rotate_enabled: asBool(d.auto_rotate_enabled),
    silent_or_vibrate: asBool(d.silent_or_vibrate),
    root_detected: asBool(d.root_detected),
    mock_location: asBool(d.mock_location),
    ...(typeof d.ready === 'boolean' ? { ready: d.ready } : {}),
  }
}

function browserWindow(): (Window & { FlowCBTNative?: FlowCBTNativeBridge }) | null {
  try {
    return typeof window === 'undefined' ? null : window as Window & { FlowCBTNative?: FlowCBTNativeBridge }
  } catch {
    return null
  }
}

export function nativeAndroidBridge(): FlowCBTNativeBridge | null {
  const w = browserWindow()
  const bridge = w?.FlowCBTNative
  return bridge && typeof bridge === 'object' ? bridge : null
}

export function isNativeAndroidApp(): boolean {
  if (nativeAndroidBridge()) return true
  try {
    return typeof navigator !== 'undefined' && /FlowCBTAndroid\//.test(navigator.userAgent || '')
  } catch {
    return false
  }
}

export function isMobileBrowser(): boolean {
  if (isNativeAndroidApp()) return false
  try {
    if (typeof navigator === 'undefined') return false
    return /Android|iPhone|iPad|iPod|Mobile|Windows Phone|Opera Mini/i.test(navigator.userAgent || '')
  } catch {
    return false
  }
}

export function readNativeDeviceStatus(): NativeDeviceStatus | null {
  const bridge = nativeAndroidBridge()
  if (!bridge?.getDeviceStatus) return null
  try {
    const raw = bridge.getDeviceStatus()
    const parsed = typeof raw === 'string' ? JSON.parse(raw) as unknown : raw
    return normalizeStatus(parsed)
  } catch {
    return null
  }
}

export function openNativeDeviceCheck(): boolean {
  const bridge = nativeAndroidBridge()
  if (!bridge?.openDeviceCheck) return false
  try {
    bridge.openDeviceCheck()
    return true
  } catch {
    return false
  }
}
