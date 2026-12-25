import test from 'node:test'
import assert from 'node:assert/strict'
import {
  STUDENT_MEDIA_LIMITS,
  collectQuestionMediaPaths,
  collectStudentMediaPaths,
  isSupportedStudentMediaMime,
  normalizeStudentMediaPath,
  planMediaCacheEviction,
  studentMediaCacheKey,
  studentMediaRequestPath,
} from './media-cache-utils.ts'

const path = '/api/v1/media/question.png'

test('media cache key partitions account + path + MIME and rejects unsafe values', () => {
  const key = studentMediaCacheKey('account-a', path, 'image/png')
  assert.deepEqual(JSON.parse(key), ['account-a', path, 'image/png'])
  assert.notEqual(key, studentMediaCacheKey('account-b', path, 'image/png'))
  assert.notEqual(key, studentMediaCacheKey('account-a', '/api/v1/media/other.png', 'image/png'))
  assert.notEqual(key, studentMediaCacheKey('account-a', path, 'image/jpeg'))
  assert.throws(() => studentMediaCacheKey('', path, 'image/png'))
  assert.throws(() => studentMediaCacheKey('account-a', 'https://evil.example/x.png', 'image/png'))
  assert.throws(() => studentMediaCacheKey('account-a', '/api/v1/media/../secret', 'image/png'))
  assert.throws(() => studentMediaCacheKey('account-a', path, 'text/html'))
  assert.equal(studentMediaRequestPath(path), '/media/question.png')
  assert.equal(normalizeStudentMediaPath('/api/v1/media/a&amp;b.png'), '/api/v1/media/a&b.png')
})

test('package preload finds body, stimulus, options, and matching media exactly once', () => {
  const questions = [{
    id: 'q1', type: 'matching',
    body: `<p>Body</p><img src="${path}" alt="body">`,
    stimulus: { content: '<img src="/api/v1/media/stimulus.png">' },
    options: [{ id: 'unused', text: '<img src="/api/v1/media/option.png">' }],
    left: [{ id: 'l1', text: `<img src="${path}">` }],
    right: [{ id: 'r1', text: '<img src="/api/v1/media/right.png">' },
      { id: 'r2', text: '<img src="https://evil.example/tracker.png"><img src="data:image/png;base64,AA==">' }],
  }]
  assert.deepEqual(new Set(collectQuestionMediaPaths(questions)), new Set([
    path,
    '/api/v1/media/stimulus.png',
    '/api/v1/media/option.png',
    '/api/v1/media/right.png',
  ]))
  assert.deepEqual(collectStudentMediaPaths(null, '', '<p>plain</p>'), [])
})

test('MIME allowlist normalizes parameters and rejects active/content mismatches', () => {
  assert.equal(isSupportedStudentMediaMime('Image/PNG; charset=binary'), true)
  assert.equal(isSupportedStudentMediaMime('image/webp'), true)
  assert.equal(isSupportedStudentMediaMime('image/svg+xml'), false)
  assert.equal(isSupportedStudentMediaMime('text/html'), false)
})

test('LRU enforces entry and byte hard limits while considering the new row last', () => {
  const entries = [
    { key: 'old', size: 40, last_accessed: 1 },
    { key: 'middle', size: 40, last_accessed: 2 },
    { key: 'new', size: 40, last_accessed: 3 },
  ]
  assert.deepEqual(planMediaCacheEviction(entries, {
    maxEntries: 2, maxTotalBytes: 1000, maxEntryBytes: 100,
  }, 'new'), ['old'])
  assert.deepEqual(planMediaCacheEviction(entries, {
    maxEntries: 40, maxTotalBytes: 79, maxEntryBytes: 100,
  }, 'new'), ['old', 'middle'])
  assert.deepEqual(planMediaCacheEviction(entries, {
    maxEntries: 40, maxTotalBytes: 120, maxEntryBytes: 100,
  }, 'new'), [])
})

test('selected production cache limits are explicit hard bounds', () => {
  assert.deepEqual(STUDENT_MEDIA_LIMITS, {
    maxEntries: 40,
    maxTotalBytes: 12 * 1024 * 1024,
    maxEntryBytes: 2 * 1024 * 1024,
  })
})
