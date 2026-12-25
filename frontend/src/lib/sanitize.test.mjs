import test from 'node:test'
import assert from 'node:assert/strict'
import { renderRich, sanitizeRich } from './sanitize.ts'

test('format allowlist dipertahankan dan atribut/script aktif dibuang', () => {
  const result = sanitizeRich('<p class="x" onclick="alert(1)">Halo <strong>dunia</strong><script>alert(1)</script><style>body{}</style></p>')
  assert.equal(result, '<p>Halo <b>dunia</b></p>')
  assert.doesNotMatch(result, /onclick|<script|<style|class=/i)
})

test('gambar media internal mempertahankan alt/dimensi tetapi tidak event handler', () => {
  const result = sanitizeRich('<img src="/api/v1/media/grafik.png" alt="Grafik &amp; tabel" width="320" height="180" loading="lazy" onerror="alert(1)" srcset="x 2x" style="background:url(javascript:alert(1))">')
  assert.equal(result, '<p><img src="/api/v1/media/grafik.png" alt="Grafik &amp; tabel" width="320" height="180" loading="lazy"></p>')
  assert.doesNotMatch(result, /onerror|srcset|style=|javascript:/i)
})

test('data raster aman dipertahankan; URL aktif/external/SVG ditolak', () => {
  const raster = sanitizeRich('<img src="data:image/png;base64,aGVsbG8=" alt="titik">')
  assert.match(raster, /^<p><img src="data:image\/png;base64,aGVsbG8=" alt="titik"><\/p>$/)
  for (const src of [
    'javascript:alert(1)',
    'java&#x73;cript:alert(1)',
    'https://example.com/x.png',
    'data:image/svg+xml;base64,PHN2Zz48c2NyaXB0PmFsZXJ0KDEpPC9zY3JpcHQ+PC9zdmc+',
    '/api/v1/media/../secret',
  ]) {
    assert.equal(sanitizeRich(`<img src="${src}" alt="x">`), '', src)
  }
})

test('tabel dan atribut struktural aman dipertahankan tanpa wrapper paragraf', () => {
  const result = sanitizeRich('<table class="x" onclick="alert(1)"><thead><tr><th colspan="2" rowspan="1" scope="col">A</th></tr></thead><tbody><tr><td colspan="999">B</td></tr></tbody></table>')
  assert.equal(result, '<table><thead><tr><th colspan="2" rowspan="1" scope="col">A</th></tr></thead><tbody><tr><td>B</td></tr></tbody></table>')
  assert.doesNotMatch(result, /^<p>|<p>$|onclick|class=|999/)
})

test('tanda > dalam atribut berkutip tidak memotong parser', () => {
  const result = sanitizeRich('<img src="/api/v1/media/x.png" alt="a > b" onerror="alert(1)"><p>setelah</p>')
  assert.equal(result, '<img src="/api/v1/media/x.png" alt="a &gt; b"><p>setelah</p>')
})

test('konten SVG/MathML/iframe/template tidak dapat menjadi jalur mutation XSS', () => {
  const result = sanitizeRich('<svg><img src="/api/v1/media/x.png" onerror="alert(1)"></svg><math><mtext></math><img src="javascript:alert(1)"><iframe srcdoc="<script>alert(1)</script>"></iframe><template><img src="x" onerror="alert(1)"></template><p>aman</p>')
  assert.equal(result, '<p>aman</p>')
})

test('atribut list yang aman dipertahankan dan nilai berbahaya dibuang', () => {
  const result = sanitizeRich('<ol start="3" type="a" data-marker="a" onclick="alert(1)"><li>A</li></ol><ol start="javascript:alert(1)" type="x"><li>B</li></ol>')
  assert.equal(result, '<ol start="3" type="a" data-marker="a"><li>A</li></ol><ol><li>B</li></ol>')
})

test('renderRich meng-escape teks biasa dan sanitasi bersifat idempoten untuk konten umum', () => {
  assert.equal(renderRich('5 < 10 & aman'), '<p>5 &lt; 10 &amp; aman</p>')
  const source = '<p>A &amp; B<img src="/api/v1/media/x.png" alt="x"><table><tr><td>C</td></tr></table></p>'
  const once = sanitizeRich(source)
  assert.equal(sanitizeRich(once), once)
})
