import test from 'node:test'
import assert from 'node:assert/strict'
import {
  buildTelemetryEvent,
  classifyDevice,
  createTelemetryClient,
  sanitizeTelemetryProps,
  shouldSampleTelemetry,
  telemetryPageKey,
  TELEMETRY_EVENTS,
} from './telemetryCore.ts'

test('allowlist event menolak nama bebas dan props PII', () => {
  assert.equal(buildTelemetryEvent('answer.text', {}), null)
  assert.ok(buildTelemetryEvent('funnel.exam_published', {}))
  const props = sanitizeTelemetryProps({
    count: 12, page: '/students/:id', code: 'VALIDATION',
    name: 'Budi', answer: 'A', token: 'rahasia', email: 'a@b.c', nested: { x: 1 },
    long: 'x'.repeat(200),
  })
  assert.deepEqual(props, { count: 12, page: '/students/:id', code: 'VALIDATION' })
  assert.deepEqual(sanitizeTelemetryProps({ page: 'bad page!' }), {})
})

test('page key menormalkan ID dan angka; device class kasar', () => {
  assert.equal(telemetryPageKey('/students/5ca32f73-cd4a-4636-8528-4469e604e9e4'), '/students/:id')
  assert.equal(telemetryPageKey('/reports/live/123?x=1'), '/reports/live/:n')
  assert.equal(classifyDevice('Mozilla/5.0 (iPhone; CPU iPhone OS 17_0)', 5), 'mobile')
  assert.equal(classifyDevice('Mozilla/5.0 (iPad; CPU OS 17_0)', 5), 'tablet')
  assert.equal(classifyDevice('Mozilla/5.0 (X11; Linux x86_64)', 0), 'desktop')
  assert.equal(classifyDevice('', 0), 'unknown')
})

test('sampling web vitals dan validasi durasi/error code', () => {
  assert.equal(shouldSampleTelemetry('funnel.exam_published', () => 0.99), true)
  assert.equal(shouldSampleTelemetry('web_vital.lcp', () => 0.75), false)
  assert.equal(shouldSampleTelemetry('web_vital.lcp', () => 0.1), true)
  const lcp = buildTelemetryEvent('web_vital.lcp', { durationMs: 1234.6, deviceClass: 'mobile' })
  assert.equal(lcp?.duration_ms, 1235)
  assert.equal(lcp?.device_class, 'mobile')
  assert.equal(buildTelemetryEvent('web_vital.lcp', { durationMs: -1 })?.duration_ms, undefined)
  assert.equal(buildTelemetryEvent('sync.batch_sent', { errorCode: 'bad code!' }), null)
})

test('client mengantre, memotong batch, dan membuang event saat antrean penuh', async () => {
  const sent = []
  let now = 0
  const client = createTelemetryClient({
    autoFlushMs: 0,
    maxBatch: 3,
    maxQueue: 4,
    send: async batch => { sent.push(batch.map(e => e.event)) },
    random: () => 0.1,
    deviceClass: 'desktop',
  })
  for (let i = 0; i < 4; i++) assert.equal(client.track('funnel.answer_saved_ack', { count: i }), true)
  await Promise.resolve()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.deepEqual(sent, [['funnel.answer_saved_ack', 'funnel.answer_saved_ack', 'funnel.answer_saved_ack']])
  assert.equal(client.pending(), 1)
  await client.flush()
  assert.equal(client.pending(), 0)
  assert.equal(sent.length, 2)
  assert.equal(client.track('unknown.event'), false)
  assert.ok(TELEMETRY_EVENTS.includes('sync.dead_letter'))
})
