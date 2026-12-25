import test from 'node:test'
import assert from 'node:assert/strict'
import {
  SessionGeneration,
  STAFF_SESSION_LOCK_NAME,
  STAFF_SESSION_STORAGE_KEY,
  clearStaffQueryCache,
  withStaffSessionLock,
} from './staffSession.ts'

test('capture token legacy menginisialisasi akun tanpa membuat token lama menjadi current kembali', () => {
  const sessions = new SessionGeneration()
  const legacy = sessions.capture('user-a')
  assert.equal(sessions.isCurrent(legacy), true)

  const beforeLogin = sessions.capture('user-a')
  sessions.advance('user-b')
  const lateOldRequest = sessions.capture('user-a')
  assert.equal(sessions.isCurrent(beforeLogin), false)
  assert.equal(sessions.isCurrent(lateOldRequest), false)
  assert.equal(sessions.isCurrent(sessions.capture('user-b')), true)
})

test('logout/login akun yang sama tetap menaikkan generation dan menolak refresh lama', () => {
  const sessions = new SessionGeneration()
  sessions.advance('user-a')
  const oldRefresh = sessions.capture('user-a')
  sessions.advance('') // logout
  sessions.advance('user-a') // login kembali dengan akun sama
  assert.equal(sessions.isCurrent(oldRefresh), false)
  assert.equal(sessions.isCurrent(sessions.capture('user-a')), true)
})

test('cleanup REFRESH_REQUIRED hanya berjalan untuk generation+akun pemulai yang masih aktif', () => {
  const sessions = new SessionGeneration()
  sessions.advance('user-a')
  const started = sessions.capture('user-a')
  let cleanups = 0
  const cleanupIfCurrent = snapshot => {
    if (!sessions.isCurrent(snapshot)) return false
    cleanups += 1
    sessions.advance('')
    return true
  }

  sessions.advance('user-b')
  assert.equal(cleanupIfCurrent(started), false)
  assert.equal(cleanups, 0)
  assert.equal(sessions.isCurrent(sessions.capture('user-b')), true)

  const currentB = sessions.capture('user-b')
  assert.equal(cleanupIfCurrent(currentB), true)
  assert.equal(cleanups, 1)
  assert.equal(sessions.isCurrent(currentB), false)
})

test('QueryClient di-cancel dan auth/me serta seluruh cache akun dibersihkan berurutan', async () => {
  const calls = []
  const queryClient = {
    async cancelQueries() { calls.push('cancel') },
    removeQueries(filter) { calls.push(['remove', filter]) },
    clear() { calls.push('clear') },
    getQueryCache() { return { getAll: () => [] } },
  }
  await clearStaffQueryCache(queryClient)
  assert.deepEqual(calls, [
    'cancel',
    ['remove', { queryKey: ['auth', 'me'] }],
    'clear',
  ])
})

test('QueryClient yang masih berisi data setelah clear membuat strict cleanup gagal', async () => {
  const queryClient = {
    async cancelQueries() {},
    removeQueries() {},
    clear() {},
    getQueryCache() { return { getAll: () => [{ queryKey: ['auth', 'me'] }] } },
  }
  await assert.rejects(clearStaffQueryCache(queryClient), /Query cache staf masih tersisa/)
})

test('generation+account persisten di-read ulang oleh instance tab lain', () => {
  const values = new Map()
  const storage = {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
  }
  const tabA = new SessionGeneration(storage)
  const tabB = new SessionGeneration(storage)
  tabA.advance('user-a')
  const staleA = tabA.capture('user-a')
  assert.equal(tabB.capture('user-a').generation, staleA.generation)
  assert.equal(JSON.parse(values.get(STAFF_SESSION_STORAGE_KEY)).accountId, 'user-a')

  tabB.advance('user-b')
  assert.equal(tabA.isCurrent(staleA), false)
  assert.equal(tabA.isCurrent(tabA.capture('user-a')), false)
  assert.equal(tabA.isCurrent(tabA.capture('user-b')), true)
  assert.equal(JSON.parse(values.get(STAFF_SESSION_STORAGE_KEY)).accountId, 'user-b')
})

test('Web Locks eksklusif dipakai dengan nama lock staf yang stabil', async () => {
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  const calls = []
  let tail = Promise.resolve()
  let active = 0
  let maximum = 0
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: {
      locks: {
        async request(name, options, callback) {
          calls.push({ name, options })
          const previous = tail
          let release
          tail = new Promise(resolve => { release = resolve })
          await previous
          active += 1
          maximum = Math.max(maximum, active)
          try { return await callback() } finally {
            active -= 1
            release()
          }
        },
      },
    },
  })
  try {
    const results = await Promise.all([
      withStaffSessionLock(async () => {
        await new Promise(resolve => setTimeout(resolve, 15))
        return 'first'
      }),
      withStaffSessionLock(async () => 'second'),
    ])
    assert.deepEqual(results, ['first', 'second'])
    assert.equal(maximum, 1)
    assert.equal(calls.length, 2)
    assert.ok(calls.every(call => call.name === STAFF_SESSION_LOCK_NAME && call.options.mode === 'exclusive'))
  } finally {
    if (descriptor) Object.defineProperty(globalThis, 'navigator', descriptor)
    else Reflect.deleteProperty(globalThis, 'navigator')
  }
})
