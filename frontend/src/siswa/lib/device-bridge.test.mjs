import test from 'node:test'
import assert from 'node:assert/strict'
import {
  isMobileBrowser,
  isNativeAndroidApp,
  openNativeDeviceCheck,
  readNativeDeviceStatus,
} from './device-bridge.ts'

function withWindow(value, fn) {
  const prevWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
  const prevNav = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  Object.defineProperty(globalThis, 'window', { configurable: true, value })
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { userAgent: value?.navigator?.userAgent ?? '' } })
  try { return fn() } finally {
    if (prevWindow) Object.defineProperty(globalThis, 'window', prevWindow)
    else Reflect.deleteProperty(globalThis, 'window')
    if (prevNav) Object.defineProperty(globalThis, 'navigator', prevNav)
    else Reflect.deleteProperty(globalThis, 'navigator')
  }
}

test('bridge native membaca status boolean tanpa data lokasi/aplikasi', () => {
  const status = {
    app_version: '1.0.0',
    usage_access: true,
    dnd_access: true,
    location_permission: true,
    gps_enabled: true,
    bluetooth_enabled: false,
    auto_rotate_enabled: false,
    silent_or_vibrate: true,
    root_detected: false,
    mock_location: false,
  }
  let opened = false
  withWindow({
    navigator: { userAgent: 'Mozilla/5.0 (Linux; Android 14) FlowCBTAndroid/1.0.0' },
    FlowCBTNative: {
      getDeviceStatus: () => JSON.stringify(status),
      openDeviceCheck: () => { opened = true },
    },
  }, () => {
    assert.equal(isNativeAndroidApp(), true)
    assert.equal(isMobileBrowser(), false)
    assert.deepEqual(readNativeDeviceStatus(), status)
    assert.equal(openNativeDeviceCheck(), true)
    assert.equal(opened, true)
  })
})

test('browser mobile bukan aplikasi native dan tidak punya status perangkat', () => {
  withWindow({ navigator: { userAgent: 'Mozilla/5.0 (Linux; Android 14; SM-A145) Mobile Safari/537.36' } }, () => {
    assert.equal(isNativeAndroidApp(), false)
    assert.equal(isMobileBrowser(), true)
    assert.equal(readNativeDeviceStatus(), null)
    assert.equal(openNativeDeviceCheck(), false)
  })
})

test('desktop bukan mobile dan status JSON rusak diabaikan', () => {
  withWindow({
    navigator: { userAgent: 'Mozilla/5.0 (X11; Linux x86_64) Chrome/120 Safari/537.36' },
    FlowCBTNative: { getDeviceStatus: () => '{rusak' },
  }, () => {
    assert.equal(isNativeAndroidApp(), true)
    assert.equal(isMobileBrowser(), false)
    assert.equal(readNativeDeviceStatus(), null)
  })
})
