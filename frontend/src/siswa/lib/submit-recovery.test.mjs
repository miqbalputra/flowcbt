import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..')
const mockKey = '__flowcbtSubmitRecoveryTest'

function json(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function storageMock() {
  const values = new Map()
  return {
    get length() { return values.size },
    key: index => [...values.keys()][index] ?? null,
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: key => values.delete(key),
    clear: () => values.clear(),
  }
}

function token(subject) {
  const encode = value => Buffer.from(JSON.stringify(value)).toString('base64url')
  return `${encode({ alg: 'HS256', typ: 'JWT' })}.${encode({ sub: subject, typ: 'student', role: 'student' })}.signature`
}

function directState(patch = {}, rowPatch = {}) {
  const envelope = {
    client_event_id: 'direct-a1', attempt_id: 'a1', type: 'submit',
    payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2, transport: 'direct',
  }
  return {
    attempt: {
      attempt_id: 'a1', exam_name: 'Ujian', questions: [], deadline_at: 0,
      server_offset: 0, started_at: 1, status: 'pending_sync',
      submit_event_id: 'direct-a1', submit_phase: 'send_attempted',
      submit_client_elapsed_ms: 1234,
      submit_transport: 'direct', submit_envelope: envelope,
      ...patch,
    },
    eventId: 'direct-a1',
    row: {
      client_event_id: 'direct-a1', attempt_id: 'a1', type: 'submit',
      payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2,
      writer_id: 'direct', ...rowPatch,
    },
    duplicates: [],
  }
}

function emptySnapshot() {
  return { pending: 0, deadLetters: 0, resolvedDeadLetters: 0, rejected: 0, rows: [] }
}

function recoveryHarness(state, submitAttempt) {
  return {
    getDurableSubmitState: async () => state,
    ensureDurableSubmit: async () => { throw new Error('ensureDurableSubmit tidak boleh dipanggil') },
    commitSubmitResult: async () => { throw new Error('commitSubmitResult tidak boleh dipanggil') },
    resolveNonSubmitRowsAfterFinal: async () => {},
    getAttemptStatus: async () => ({ status: 'in_progress' }),
    submitAttempt,
    flushAndWait: async () => { throw new Error('flushAndWait tidak boleh dipanggil') },
    getQueueSnapshot: async () => state.row
      ? { ...emptySnapshot(), pending: 1, rows: [state.row] }
      : emptySnapshot(),
  }
}

const dependencyMock = {
  name: 'flowcbt-submit-recovery-test-dependencies',
  enforce: 'pre',
  resolveId(source, importer) {
    if (!importer?.includes('/src/siswa/lib/submit-recovery.ts')) return null
    if (source === '../db') return '\0flowcbt-test-db'
    if (source === './student-api') return '\0flowcbt-test-student-api'
    if (source === './sync') return '\0flowcbt-test-sync'
    return null
  },
  load(id) {
    if (id === '\0flowcbt-test-db') return `
      const mock = () => globalThis.${mockKey}
      export const getDurableSubmitState = (...args) => mock().getDurableSubmitState(...args)
      export const ensureDurableSubmit = (...args) => mock().ensureDurableSubmit(...args)
      export const commitSubmitResult = (...args) => mock().commitSubmitResult(...args)
      export const resolveNonSubmitRowsAfterFinal = (...args) => mock().resolveNonSubmitRowsAfterFinal(...args)
    `
    if (id === '\0flowcbt-test-student-api') return `
      const mock = () => globalThis.${mockKey}
      export const getAttemptStatus = (...args) => mock().getAttemptStatus(...args)
      export const submitAttempt = (...args) => mock().submitAttempt(...args)
    `
    if (id === '\0flowcbt-test-sync') return `
      const mock = () => globalThis.${mockKey}
      export const flushAndWait = (...args) => mock().flushAndWait(...args)
      export const getQueueSnapshot = (...args) => mock().getQueueSnapshot(...args)
    `
    return null
  },
}

async function viteServer(plugins = []) {
  return await createServer({
    configFile: false,
    root,
    logLevel: 'silent',
    appType: 'custom',
    plugins,
    resolve: { alias: { '@': path.join(root, 'src') } },
    server: { middlewareMode: true },
  })
}

test('direct recovery replay mempertahankan elapsed asli dan stop bila hilang', async t => {
  const server = await viteServer([dependencyMock])
  const originalNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  const originalMock = Object.getOwnPropertyDescriptor(globalThis, mockKey)
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { onLine: true } })
  try {
    const recovery = await server.ssrLoadModule('/src/siswa/lib/submit-recovery.ts')

    await t.test('envelope direct 1234 dikirim apa adanya tanpa flush sync atau mutasi envelope', async () => {
      const calls = []
      const state = directState()
      const originalEnvelope = structuredClone(state.attempt.submit_envelope)
      globalThis[mockKey] = recoveryHarness(state, async (...args) => {
        calls.push(args)
        return { status: 'in_progress' }
      })
      const result = await recovery.recoverSubmit('a1')
      assert.deepEqual(calls, [['a1', 'direct-a1', 1234]])
      assert.deepEqual(state.attempt.submit_envelope, originalEnvelope)
      assert.match(result.message, /elapsed asli/)
      assert.equal(result.accepted, false)
    })

    await t.test('mismatch elapsed attempt/envelope/row adalah conflict dengan zero submit', async () => {
      const calls = []
      const state = directState({ submit_client_elapsed_ms: 4321 })
      globalThis[mockKey] = recoveryHarness(state, async (...args) => {
        calls.push(args)
        return { status: 'in_progress' }
      })
      const result = await recovery.recoverSubmit('a1')
      assert.equal(calls.length, 0)
      assert.match(result.message, /tidak sama/)
      assert.match(result.message, /answers:sync dilarang|answers:sync baru/)
    })

    await t.test('elapsed envelope asli hilang menghasilkan zero submit call', async () => {
      const calls = []
      const state = directState({
        submit_envelope: {
          client_event_id: 'direct-a1', attempt_id: 'a1', type: 'submit',
          payload: {}, client_ts: 10, seq: 2, transport: 'direct',
        },
      })
      globalThis[mockKey] = recoveryHarness(state, async (...args) => {
        calls.push(args)
        return { status: 'in_progress' }
      })
      const result = await recovery.recoverSubmit('a1')
      assert.equal(calls.length, 0)
      assert.match(result.message, /Metadata direct tidak lengkap/)
      assert.match(result.message, /answers:sync dilarang/)
    })

    await t.test('envelope asli tanpa submit_event_id tidak membuat deterministic ID atau network submit', async () => {
      const calls = []
      const state = directState({ submit_event_id: undefined })
      globalThis[mockKey] = recoveryHarness(state, async (...args) => {
        calls.push(args)
        return { status: 'in_progress' }
      })
      const result = await recovery.recoverSubmit('a1')
      assert.equal(calls.length, 0)
      assert.match(result.message, /Metadata direct tidak lengkap/)
      assert.equal(state.eventId, 'direct-a1', 'ID asli envelope tetap untuk audit, bukan ID deterministic baru')
    })

    await t.test('mismatch attempt/envelope/row tidak pernah flush atau replay', async () => {
      const cases = [
        directState({ attempt_id: 'attempt-lain' }),
        directState({}, { attempt_id: 'attempt-lain' }),
        directState({}, { client_event_id: 'row-lain' }),
        directState({
          submit_envelope: {
            client_event_id: 'envelope-lain', attempt_id: 'a1', type: 'submit',
            payload: { client_elapsed_ms: 1234 }, client_ts: 10, seq: 2, transport: 'direct',
          },
        }),
      ]
      for (const state of cases) {
        const calls = []
        globalThis[mockKey] = recoveryHarness(state, async (...args) => {
          calls.push(args)
          return { status: 'in_progress' }
        })
        const result = await recovery.recoverSubmit('a1')
        assert.equal(calls.length, 0)
        assert.match(result.message, /tidak sama/)
      }
    })
  } finally {
    if (originalNavigator) Object.defineProperty(globalThis, 'navigator', originalNavigator)
    else delete globalThis.navigator
    if (originalMock) Object.defineProperty(globalThis, mockKey, originalMock)
    else delete globalThis[mockKey]
    await server.close()
  }
})

test('submitAttempt mengirim client_elapsed_ms dan submitSafe tidak menebak zero', async () => {
  const server = await viteServer()
  const original = {
    fetch: globalThis.fetch,
    localStorage: Object.getOwnPropertyDescriptor(globalThis, 'localStorage'),
    location: Object.getOwnPropertyDescriptor(globalThis, 'location'),
    navigator: Object.getOwnPropertyDescriptor(globalThis, 'navigator'),
  }
  const restore = (key, descriptor) => {
    if (descriptor) Object.defineProperty(globalThis, key, descriptor)
    else delete globalThis[key]
  }
  globalThis.localStorage = storageMock()
  globalThis.location = { pathname: '/s/exams', assign: () => {} }
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { onLine: true } })
  try {
    const api = await server.ssrLoadModule('/src/lib/api.ts')
    const studentApi = await server.ssrLoadModule('/src/siswa/lib/student-api.ts')
    const session = await server.ssrLoadModule('/src/siswa/lib/session.ts')
    const access = token('student-a')
    api.setTokens(access, 'refresh-a', 'student')
    api.setStudentAccount('student-a')
    globalThis.localStorage.setItem('flowcbt.student.generation', '7')
    globalThis.localStorage.setItem('flowcbt.student.auth_nonce', 'nonce-a')
    session.captureStudentTabBinding()
    const requests = []
    globalThis.fetch = async (url, init) => {
      requests.push({ url: String(url), init })
      return json({ data: { attempt_id: 'a1', status: 'submitted' } })
    }

    const result = await studentApi.submitAttempt('a1', 'direct-a1', 1234.4)
    assert.equal(result.status, 'submitted')
    assert.equal(requests.length, 1)
    assert.equal(requests[0].url, '/api/v1/attempts/a1/submit')
    assert.deepEqual(JSON.parse(requests[0].init.body), {
      client_event_id: 'direct-a1', client_elapsed_ms: 1234,
    })
    assert.equal(new Headers(requests[0].init.headers).get('authorization'), `Bearer ${access}`)

    assert.equal(await studentApi.submitSafe('a1', 'direct-a1'), false)
    assert.equal(requests.length, 1, 'two-argument legacy call tidak boleh mengirim elapsed zero')
    assert.equal(await studentApi.submitSafe('a1', 'direct-a1', 1234), true)
    assert.equal(requests.length, 2)
    assert.deepEqual(JSON.parse(requests[1].init.body), {
      client_event_id: 'direct-a1', client_elapsed_ms: 1234,
    })

    await assert.rejects(studentApi.submitAttempt('a1', 'direct-a2', -1), /client_elapsed_ms/)
    assert.equal(requests.length, 2, 'elapsed invalid fail sebelum network')
  } finally {
    globalThis.fetch = original.fetch
    restore('localStorage', original.localStorage)
    restore('location', original.location)
    restore('navigator', original.navigator)
    await server.close()
  }
})
