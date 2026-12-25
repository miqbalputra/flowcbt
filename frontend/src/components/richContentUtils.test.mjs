import test from 'node:test'
import assert from 'node:assert/strict'
import { renderInline, renderRich } from '../lib/sanitize.ts'
import { ObjectUrlRegistry, revokeObjectUrls } from '../lib/objectUrl.ts'
import {
  isSupportedRichImageContentType,
  prepareRichContentHtml,
  richMediaErrorText,
} from './richContentUtils.ts'

test('HTML disanitasi dan src media internal dinetralkan sebelum masuk DOM', () => {
  const prepared = prepareRichContentHtml(renderRich(
    '<p>Grafik<img src="/api/v1/media/tenant/grafik.png" alt="A &amp; B" onerror="alert(1)"></p><script>alert(1)</script>',
  ))
  assert.match(prepared, /data-rich-media-src="\/api\/v1\/media\/tenant\/grafik\.png"/)
  assert.doesNotMatch(prepared, /<img[^>]*\ssrc="\/api\/v1\/media\//)
  assert.doesNotMatch(prepared, /onerror|<script|alert\(1\)/i)
  assert.match(prepared, /alt="A &amp; B"/)
})

test('data raster tetap inline sedangkan inline text tidak mendapat wrapper paragraf', () => {
  const raster = prepareRichContentHtml('<img src="data:image/png;base64,aGVsbG8=" alt="titik">')
  assert.match(raster, /<img src="data:image\/png;base64,aGVsbG8="/)
  assert.doesNotMatch(raster, /data-rich-media-src/)

  const inline = prepareRichContentHtml(renderInline('5 < 10 & aman'), true)
  assert.doesNotMatch(inline, /<\/?p>/)
  assert.match(inline, /5 &lt; 10 &amp; aman/)
  assert.equal(prepareRichContentHtml('<p>satu</p><p>dua</p>', true), '<p>satu</p><p>dua</p>')
})

test('hanya content-type raster backend yang diterima rich media', () => {
  for (const mime of ['image/png', 'image/jpeg; charset=binary', 'IMAGE/GIF', 'image/webp']) {
    assert.equal(isSupportedRichImageContentType(mime), true, mime)
  }
  for (const mime of ['', 'text/html', 'image/svg+xml', 'audio/mpeg']) {
    assert.equal(isSupportedRichImageContentType(mime), false, mime)
  }
})

test('registry merevoke setiap object URL sekali dan mendukung revoke individual', () => {
  const revoked = []
  const urls = new Set(['blob:first', 'blob:second'])
  revokeObjectUrls(urls, url => revoked.push(url))
  urls.clear()
  assert.deepEqual(revoked, ['blob:first', 'blob:second'])

  const registry = new ObjectUrlRegistry(
    blob => `blob:${blob.type}`,
    url => revoked.push(url),
  )
  const first = registry.open(new Blob(['x'], { type: 'image/png' }))
  const second = registry.open(new Blob(['y'], { type: 'image/jpeg' }))
  assert.equal(registry.size, 2)
  registry.revoke(first)
  registry.revoke(first)
  assert.equal(registry.size, 1)
  registry.clear()
  registry.clear()
  assert.equal(registry.size, 0)
  assert.deepEqual(revoked.slice(2), [first, second])
  assert.notEqual(first, second)
})

test('placeholder error mempertahankan alt sebagai accessible name', () => {
  assert.equal(richMediaErrorText(' Grafik nilai '), 'Gambar tidak dapat dimuat: Grafik nilai')
  assert.equal(richMediaErrorText(''), 'Gambar tidak dapat dimuat')
})
