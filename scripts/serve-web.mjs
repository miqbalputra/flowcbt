// Menyajikan build produksi Vite (dist) dengan proxy API & security header.
// Dipakai untuk menjalankan FlowCBT di VPS tanpa nginx:
//   ROOT=frontend/dist PORT=5173 node scripts/serve-web.mjs
//   ROOT=frontend/dist PORT=5174 node scripts/serve-web.mjs
import { createServer, request as httpRequest } from 'node:http';
import { request as httpsRequest } from 'node:https';
import { createReadStream, existsSync, statSync, realpathSync } from 'node:fs';
import { join, extname, normalize, sep } from 'node:path';

const ROOT = process.env.ROOT;
const PORT = Number(process.env.PORT || 5173);
// Pertahankan default standalone lama; production systemd/nginx harus set
// HOST=127.0.0.1 dan mengekspos hanya reverse proxy tepercaya.
const HOST = process.env.HOST || '0.0.0.0';
const API_ORIGIN = process.env.API_ORIGIN || 'http://127.0.0.1:8080';
// Batas whole HTTP body di proxy, bukan batas file. Runtime Go default memakai
// 21 MiB (22020096 byte): file 20 MiB + overhead multipart parser 1 MiB.
// Default standalone proxy ini sengaja 22 MiB (23068672 byte) sebagai margin
// outer proxy; backend tetap otoritas akhir dan UPLOAD_MAX_BYTES tetap 20 MiB.
// Override harus berupa integer byte positif; dokumentasikan bila margin proxy
// dan HTTP_MAX_UPLOAD_BYTES runtime sengaja berbeda.
const DEFAULT_MAX_UPLOAD_BYTES = 22 * 1024 * 1024; // 23068672 byte
function positiveIntegerEnv(name, fallback) {
  const raw = process.env[name];
  if (raw === undefined || raw.trim() === '') return fallback;
  const value = Number(raw);
  if (!Number.isSafeInteger(value) || value <= 0) {
    console.error(`${name} harus berupa integer byte positif`);
    process.exit(1);
  }
  return value;
}
const MAX_BODY_BYTES = positiveIntegerEnv('HTTP_MAX_UPLOAD_BYTES', DEFAULT_MAX_UPLOAD_BYTES);
const MAX_BODY_LABEL = `${MAX_BODY_BYTES} byte`;

// Deadline upstream standalone. Angka polos dibaca sebagai milidetik; nilai
// bertingkat ms/s/m/h juga diterima agar selaras dengan SHUTDOWN_TIMEOUT.
// Header dan total request adalah bound terpisah: header melindungi upstream
// yang menerima TCP tetapi diam, sedangkan total request membatasi upload/body
// yang stall. Pada request ber-body, header timer mulai setelah req.end agar
// upload yang sah tidak dipotong sebelum upstream sempat merespons. Route
// extended mempunyai budget sendiri; SSE memakai idle+session setelah header,
// bukan total request.
function durationMsEnv(name, fallback) {
  const raw = process.env[name];
  if (raw === undefined || raw.trim() === '') return fallback;
  const text = raw.trim();
  let value;
  if (/^\d+$/.test(text)) {
    value = Number(text);
  } else {
    const match = /^(\d+(?:\.\d+)?)(ms|s|m|h)$/.exec(text);
    if (!match) {
      console.error(`${name} harus berupa integer milidetik positif atau durasi ms/s/m/h`);
      process.exit(1);
    }
    const multiplier = { ms: 1, s: 1000, m: 60000, h: 3600000 }[match[2]];
    value = Number(match[1]) * multiplier;
  }
  if (!Number.isSafeInteger(value) || value <= 0) {
    console.error(`${name} harus menghasilkan integer milidetik positif`);
    process.exit(1);
  }
  return value;
}

const UPSTREAM_HEADER_TIMEOUT_MS = durationMsEnv('UPSTREAM_HEADER_TIMEOUT_MS', 10_000);
const UPSTREAM_REQUEST_TIMEOUT_MS = durationMsEnv('UPSTREAM_REQUEST_TIMEOUT_MS', 30_000);
const UPSTREAM_UPLOAD_TIMEOUT_MS = durationMsEnv('UPSTREAM_UPLOAD_TIMEOUT_MS', 5 * 60_000);
const UPSTREAM_EXTENDED_TIMEOUT_MS = durationMsEnv('UPSTREAM_EXTENDED_TIMEOUT_MS', 5 * 60_000);
const SSE_IDLE_TIMEOUT_MS = durationMsEnv('SSE_IDLE_TIMEOUT_MS', 45_000);
const SSE_SESSION_TIMEOUT_MS = durationMsEnv('SSE_SESSION_TIMEOUT_MS', 30 * 60_000);

// Hanya peer yang secara eksplisit didaftarkan boleh meneruskan chain XFF.
// Untuk CIDR/chain yang lebih kompleks gunakan nginx/Go webserve dan samakan
// allowlist dengan TRUSTED_PROXIES API.
const TRUSTED_PROXIES = new Set((process.env.TRUSTED_PROXIES || '')
  .split(',').map((value) => value.trim()).filter(Boolean));
const HOP_BY_HOP_HEADERS = [
  'connection', 'keep-alive', 'proxy-authenticate', 'proxy-authorization',
  'te', 'trailer', 'transfer-encoding', 'upgrade',
];

if (!ROOT || !existsSync(ROOT)) {
  console.error('ROOT wajib berisi direktori dist yang sudah di-build');
  process.exit(1);
}
try {
  const api = new URL(API_ORIGIN);
  if (!['http:', 'https:'].includes(api.protocol) || !api.host) throw new Error('origin tidak valid');
} catch {
  console.error('API_ORIGIN wajib berupa URL http/https absolut');
  process.exit(1);
}

const MIME = {
  '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8', '.json': 'application/json; charset=utf-8',
  '.webmanifest': 'application/manifest+json', '.svg': 'image/svg+xml',
  '.png': 'image/png', '.jpg': 'image/jpeg', '.ico': 'image/x-icon',
  '.map': 'application/json; charset=utf-8', '.woff2': 'font/woff2',
};

function securityHeaders(res, isHtml) {
  res.setHeader('X-Content-Type-Options', 'nosniff');
  res.setHeader('X-Frame-Options', 'DENY');
  res.setHeader('Referrer-Policy', 'strict-origin-when-cross-origin');
  res.setHeader('Permissions-Policy', 'camera=(self), microphone=(), geolocation=()');
  res.setHeader('Content-Security-Policy',
    "default-src 'self'; img-src 'self' data: https:; style-src 'self'; worker-src 'self'; form-action 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'self'");
  if (isHtml) res.setHeader('Cache-Control', 'no-cache');
}

function sendJSON(res, status, code, message, closeConnection = false) {
  if (res.destroyed || res.writableEnded) return;
  // Status/header tidak boleh diganti setelah stream upstream dimulai.
  if (res.headersSent) {
    res.destroy();
    return;
  }
  securityHeaders(res, false);
  res.statusCode = status;
  res.setHeader('Content-Type', 'application/json; charset=utf-8');
  if (closeConnection) res.setHeader('Connection', 'close');
  res.end(JSON.stringify({ error: { code, message } }));
}

// GET/HEAD zero-body memakai drain lokal agar klien yang tetap streaming tidak
// menerima RST sebelum sempat membaca 413. Header dikirim segera, tetapi socket
// tidak ditutup sampai body selesai/aborted; tidak ada upstream yang dibuat.
function rejectGetHeadBody(req, res) {
  if (res.destroyed || res.writableEnded) {
    req.resume();
    return;
  }
  const isHead = String(req.method || '').toUpperCase() === 'HEAD';
  let settled = false;
  let timer = null;
  const cleanup = () => {
    if (timer) clearTimeout(timer);
    req.off('end', onEnd);
    req.off('aborted', onAborted);
    req.off('error', onAborted);
    res.off('close', onClose);
  };
  const finish = (withPayload) => {
    if (settled) return;
    settled = true;
    cleanup();
    if (res.destroyed || res.writableEnded) return;
    const payload = JSON.stringify({ error: { code: 'PAYLOAD_TOO_LARGE', message: 'body GET/HEAD tidak diizinkan' } });
    res.end(withPayload && !isHead ? payload : undefined);
  };
  const onEnd = () => finish(true);
  const onAborted = () => finish(false);
  const onClose = () => {
    if (settled) return;
    settled = true;
    cleanup();
  };
  req.once('end', onEnd);
  req.once('aborted', onAborted);
  req.once('error', onAborted);
  res.once('close', onClose);
  securityHeaders(res, false);
  res.statusCode = 413;
  res.setHeader('Content-Type', 'application/json; charset=utf-8');
  res.setHeader('Connection', 'close');
  res.flushHeaders();
  // Body yang tidak pernah selesai tetap mempunyai bound. Status 413 sudah
  // dikirim, jadi timeout hanya mengakhiri drain dan menutup socket.
  timer = setTimeout(() => {
    finish(false);
    req.destroy();
  }, UPSTREAM_REQUEST_TIMEOUT_MS);
  timer.unref();
  req.resume();
}

function sendFile(res, file, status = 200) {
  securityHeaders(res, file.endsWith('.html'));
  res.statusCode = status;
  res.setHeader('Content-Type', MIME[extname(file)] || 'application/octet-stream');
  if (file.includes('/assets/')) {
    res.setHeader('Cache-Control', 'public, max-age=31536000, immutable');
  }
  const stream = createReadStream(file);
  stream.on('error', () => {
    if (!res.headersSent) sendJSON(res, 404, 'NOT_FOUND', 'File tidak ditemukan');
    else res.destroy();
  });
  // pipe menerapkan backpressure dan menunggu drain pada response statis.
  stream.pipe(res);
}

function waitForDrain(res) {
  return new Promise((resolve, reject) => {
    const cleanup = () => {
      res.off('drain', onDrain);
      res.off('close', onClose);
      res.off('error', onError);
    };
    const onDrain = () => { cleanup(); resolve(); };
    const onClose = () => { cleanup(); reject(new Error('response ditutup sebelum drain')); };
    const onError = (err) => { cleanup(); reject(err); };
    res.once('drain', onDrain);
    res.once('close', onClose);
    res.once('error', onError);
  });
}

async function writeResponseChunk(res, chunk) {
  if (res.destroyed || res.writableEnded) throw new Error('response tidak lagi dapat ditulis');
  // Jangan terus membaca upstream saat buffer response penuh: menunggu drain
  // secara otomatis memberi backpressure ke async iterator upstream.
  if (!res.write(chunk)) await waitForDrain(res);
}

const UPLOAD_METHODS = new Set(['POST', 'PUT', 'PATCH']);
const UPLOAD_PATH_MARKERS = [
  '/upload', '/import', '/media', '/snapshot', '/photo', '/avatar', '/logo', '/attachment',
];
const EXTENDED_PATH_MARKERS = ['/export', '/pdf', '/cards', '/item-analysis'];

function normalizeClassificationPath(pathname) {
  return String(pathname || '').toLowerCase().replace(/\/+$/, '');
}

// Samakan klasifikasi dengan httpruntime.Classify: multipart adalah sinyal
// utama, sedangkan marker path menangkap endpoint upload yang Content-Type-nya
// tidak benar. Method dan path ordinary JSON tidak boleh mendapat budget upload.
function isUploadRequest(method, pathname, contentType) {
  if (!UPLOAD_METHODS.has(String(method || '').toUpperCase())) return false;
  const normalizedType = String(contentType || '').trim().toLowerCase();
  const mediaType = normalizedType.split(';', 1)[0].trim();
  if (mediaType.startsWith('multipart/') || normalizedType.startsWith('multipart/')) return true;
  const normalizedPath = normalizeClassificationPath(pathname);
  return UPLOAD_PATH_MARKERS.some((marker) => normalizedPath.includes(marker));
}

function isExtendedRequest(pathname) {
  const normalizedPath = normalizeClassificationPath(pathname);
  return EXTENDED_PATH_MARKERS.some((marker) => normalizedPath.includes(marker));
}

function proxyAPI(req, res) {
  // URL.pathname mempertahankan percent-encoding. Dekode hanya untuk class
  // route; target di bawah tetap memakai req.url asli tanpa perubahan.
  let pathname;
  try {
    pathname = decodeURIComponent(new URL(req.url, 'http://localhost').pathname).replace(/\/+$/, '');
  } catch {
    req.resume();
    sendJSON(res, 400, 'BAD_REQUEST', 'Encoding path tidak valid', true);
    return;
  }

  let target;
  try {
    target = new URL(API_ORIGIN + req.url);
  } catch {
    req.resume();
    sendJSON(res, 502, 'BAD_GATEWAY', 'API origin tidak valid');
    return;
  }

  const method = (req.method || 'GET').toUpperCase();
  const rawLength = req.headers['content-length'];
  const declaredLength = rawLength === undefined ? 0 : Number(rawLength);
  const transferEncoding = req.headers['transfer-encoding'];
  const methodWithoutBody = method === 'GET' || method === 'HEAD';
  // Method lain tetap diperlakukan sebagai stream sampai req.end. GET/HEAD
  // hanya mempunyai body bila framing-nya menyatakan demikian.
  const hasBody = !methodWithoutBody || declaredLength > 0 || transferEncoding !== undefined;
  if (rawLength !== undefined && (!Number.isSafeInteger(declaredLength) || declaredLength < 0)) {
    req.resume();
    sendJSON(res, 400, 'BAD_REQUEST', 'Content-Length tidak valid', true);
    return;
  }
  // Kontrak standalone untuk GET/HEAD adalah zero-body: tolak framing body
  // sebelum upstream dibuat, lalu tutup koneksi agar sisa byte tidak menjadi
  // request baru. Content-Length: 0 dan request tanpa framing tetap normal.
  if (methodWithoutBody && hasBody) {
    rejectGetHeadBody(req, res);
    return;
  }
  // Tolak lebih awal bila deklarasi sudah melampaui batas. Body tetap di-drain
  // tanpa disimpan, dan koneksi ditutup agar sisa byte tidak jadi request baru.
  if (hasBody && declaredLength > MAX_BODY_BYTES) {
    req.resume();
    sendJSON(res, 413, 'PAYLOAD_TOO_LARGE', `body terlalu besar (maks ${MAX_BODY_LABEL})`, true);
    return;
  }

  const ip = req.socket.remoteAddress || '';
  const priorXFF = req.headers['x-forwarded-for'];
  const headers = { ...req.headers, host: target.host };
  for (const name of HOP_BY_HOP_HEADERS) delete headers[name];
  delete headers.forwarded;
  delete headers.expect;
  // Jangan percaya XFF dari peer yang tidak terdaftar. Peer tepercaya boleh
  // menambahkan dirinya ke chain; API tetap memvalidasi chain dari kanan.
  headers['x-forwarded-for'] = TRUSTED_PROXIES.has(ip) && priorXFF ? `${priorXFF}, ${ip}` : ip;
  headers['x-real-ip'] = ip;
  headers['x-forwarded-host'] = req.headers.host || target.host;
  headers['x-forwarded-proto'] = req.socket.encrypted ? 'https' : 'http';
  if (!hasBody) delete headers['content-length'];

  const requestImpl = target.protocol === 'https:' ? httpsRequest : httpRequest;
  const upload = isUploadRequest(method, pathname, req.headers['content-type']);
  // Prioritas mengikuti Go: upload lebih dulu, lalu extended, lalu ordinary.
  const extended = !upload && isExtendedRequest(pathname);
  const sseRequest = pathname === '/api/v1/reports/live/stream';
  let upstream = null;
  let upstreamResponse = null;
  let requestComplete = false;
  let limitReached = false;
  let failed = false;
  let received = 0;
  let sseMode = false;
  let resetSSEIdle = null;
  const timers = new Map();
  const timerTokens = new Map();

  const clearTimer = (name) => {
    const timer = timers.get(name);
    if (timer) clearTimeout(timer);
    timers.delete(name);
    // Token mencegah callback yang sudah diantri dari timer lama mematikan
    // stream setelah idle timer berhasil di-reset.
    timerTokens.delete(name);
  };
  const clearTimers = () => {
    for (const name of [...timers.keys()]) clearTimer(name);
  };
  const armTimer = (name, milliseconds, onTimeout) => {
    clearTimer(name);
    const token = {};
    timerTokens.set(name, token);
    const timer = setTimeout(() => {
      if (timerTokens.get(name) !== token) return;
      timers.delete(name);
      timerTokens.delete(name);
      onTimeout();
    }, milliseconds);
    timer.unref();
    timers.set(name, timer);
  };
  const destroyUpstream = () => {
    if (upstream && !upstream.destroyed) upstream.destroy();
    if (upstreamResponse && !upstreamResponse.destroyed) upstreamResponse.destroy();
  };
  const fail = (status, code, message) => {
    if (failed || limitReached || res.destroyed || res.writableEnded) return;
    failed = true;
    clearTimers();
    // Setelah header/partial response, JSON error tidak boleh disisipkan ke
    // stream. Destroy adalah satu-satunya sinyal kegagalan yang aman.
    if (res.headersSent) res.destroy();
    else sendJSON(res, status, code, message, true);
    destroyUpstream();
    if (!requestComplete) req.resume();
  };
  const cancel = () => {
    if (failed || limitReached) return;
    failed = true;
    clearTimers();
    destroyUpstream();
    if (!res.destroyed && !res.writableEnded) res.destroy();
  };
  const armHeaderTimer = () => {
    armTimer('header', UPSTREAM_HEADER_TIMEOUT_MS, () => {
      fail(504, 'UPSTREAM_HEADER_TIMEOUT', 'Upstream tidak mengirim header sebelum deadline');
    });
  };
  const armTotalTimer = () => {
    // Semua route mempunyai bound sampai response diidentifikasi. Timer ini
    // dibatalkan oleh armSSETimers hanya untuk stream SSE yang sebenarnya;
    // response error/non-SSE pada path SSE tetap memakai deadline request biasa.
    // hasBody hanya mengatur timing header; budget total ditentukan oleh class.
    let timeout = UPSTREAM_REQUEST_TIMEOUT_MS;
    let code = 'UPSTREAM_REQUEST_TIMEOUT';
    let message = 'Request upstream melampaui deadline';
    if (upload) {
      timeout = UPSTREAM_UPLOAD_TIMEOUT_MS;
      code = 'UPSTREAM_UPLOAD_TIMEOUT';
      message = 'Upload atau response upstream melampaui deadline';
    } else if (extended) {
      timeout = UPSTREAM_EXTENDED_TIMEOUT_MS;
      code = 'UPSTREAM_EXTENDED_TIMEOUT';
      message = 'Request extended upstream melampaui deadline';
    }
    armTimer('total', timeout, () => fail(504, code, message));
  };
  const armSSETimers = () => {
    clearTimer('total');
    armTimer('session', SSE_SESSION_TIMEOUT_MS, () => {
      fail(504, 'SSE_SESSION_TIMEOUT', 'Sesi SSE melampaui batas maksimum');
    });
    resetSSEIdle = () => {
      if (failed || limitReached || res.destroyed || res.writableEnded) return;
      armTimer('idle', SSE_IDLE_TIMEOUT_MS, () => {
        fail(504, 'SSE_IDLE_TIMEOUT', 'SSE tidak mengirim heartbeat/data sebelum idle deadline');
      });
    };
    resetSSEIdle();
  };

  armTotalTimer();
  try {
    upstream = requestImpl(target, { method, headers }, (response) => {
      upstreamResponse = response;
      if (failed || res.destroyed || res.writableEnded) {
        response.destroy();
        return;
      }
      if (limitReached) {
        response.resume();
        return;
      }
      clearTimer('header');
      const contentType = String(response.headers['content-type'] || '').toLowerCase();
      const statusCode = response.statusCode || 200;
      sseMode = contentType.includes('text/event-stream') ||
        (sseRequest && statusCode === 200 && contentType === '');
      if (sseMode) armSSETimers();
      response.on('error', () => fail(502, 'BAD_GATEWAY', 'API tidak tersedia'));

      void (async () => {
        try {
          res.statusCode = response.statusCode || 502;
          for (const [name, value] of Object.entries(response.headers)) {
            if (value !== undefined && !HOP_BY_HOP_HEADERS.includes(name)) res.setHeader(name, value);
          }
          // Header keamanan boundary tidak boleh ditimpa oleh upstream.
          securityHeaders(res, false);
          // Kirim header segera agar SSE tidak menunggu chunk pertama.
          res.flushHeaders();
          for await (const chunk of response) {
            if (failed || limitReached || res.destroyed || res.writableEnded) {
              response.destroy();
              return;
            }
            // Chunk data maupun comment heartbeat adalah aktivitas SSE. Reset
            // juga setelah write sukses agar backpressure tidak memakai chunk
            // yang belum benar-benar diteruskan sebagai heartbeat palsu.
            if (sseMode && resetSSEIdle) resetSSEIdle();
            await writeResponseChunk(res, chunk);
            if (sseMode && resetSSEIdle) resetSSEIdle();
          }
          if (!failed && !limitReached && !res.destroyed && !res.writableEnded) res.end();
        } catch {
          if (failed || limitReached || res.destroyed || res.writableEnded) return;
          fail(502, 'BAD_GATEWAY', 'API tidak tersedia');
        }
      })();
    });
  } catch {
    fail(502, 'BAD_GATEWAY', 'API tidak tersedia');
    return;
  }
  // Request ber-body boleh mengambil waktu lama sebelum upstream mengirim
  // header. Header timer untuk hasBody dimulai pada req.end di bawah; route
  // tanpa body dibatasi sejak upstream request dibuat. Klasifikasi upload tidak
  // mengubah timing ini dan hanya memilih budget total di armTotalTimer.
  if (!hasBody) armHeaderTimer();

  const rejectLargeBody = () => {
    if (limitReached || failed || res.writableEnded || res.destroyed) return;
    limitReached = true;
    clearTimers();
    sendJSON(res, 413, 'PAYLOAD_TOO_LARGE', `body terlalu besar (maks ${MAX_BODY_LABEL})`, true);
    destroyUpstream();
    // Lanjutkan membuang body tanpa buffer/forward agar klien dapat menerima
    // 413; Connection: close mencegah sisa byte ditafsirkan sebagai request baru.
    req.resume();
  };

  upstream.on('error', () => fail(502, 'BAD_GATEWAY', 'API tidak tersedia'));

  req.on('data', (chunk) => {
    if (!hasBody || failed || limitReached || upstream.destroyed || res.destroyed) return;
    received += chunk.length;
    if (received > MAX_BODY_BYTES) {
      rejectLargeBody();
      return;
    }
    // ClientRequest adalah writable stream: pause request saat buffer upstream
    // penuh dan lanjutkan hanya setelah drain. Whole upload tidak di-buffer.
    if (!upstream.write(chunk)) {
      req.pause();
      upstream.once('drain', () => {
        if (!failed && !limitReached && !upstream.destroyed && !res.destroyed) req.resume();
      });
    }
  });
  req.on('end', () => {
    if (!hasBody || failed || limitReached) return;
    requestComplete = true;
    if (!upstream.destroyed) {
      armHeaderTimer();
      upstream.end();
    }
  });
  req.on('aborted', cancel);
  req.on('error', cancel);
  res.on('close', () => {
    clearTimers();
    if (res.writableEnded) return;
    failed = true;
    destroyUpstream();
    req.destroy();
  });
  res.on('finish', () => {
    clearTimers();
    // Upstream boleh menjawab sebelum upload selesai; jangan terus mengunggah
    // setelah response final dikirim. Body sisa hanya di-drain/dibuang.
    if (!requestComplete) {
      destroyUpstream();
      if (failed || limitReached) req.destroy();
      else req.resume();
    }
  });

  if (!hasBody) {
    requestComplete = true;
    req.resume();
    upstream.end();
  }
}

const server = createServer(async (req, res) => {
  let url;
  try {
    url = new URL(req.url, 'http://localhost');
  } catch {
    req.resume();
    sendJSON(res, 400, 'BAD_REQUEST', 'URL tidak valid', true);
    return;
  }

  // X-05: jangan pernah menyajikan sumber TypeScript / file Vite internal.
  if (/^\/(src|@vite|@react-refresh)(\/|$)/.test(url.pathname) || /\.(tsx?|map)$/.test(url.pathname)) {
    securityHeaders(res, false);
    res.statusCode = 404;
    return res.end('Not found');
  }

  // Proxy API same-origin ke Go API. Request dan response di-stream; SSE tidak
  // boleh di-buffer. Limit whole body request mengikuti HTTP_MAX_UPLOAD_BYTES.
  if (url.pathname.startsWith('/api/')) {
    proxyAPI(req, res);
    return;
  }

  let path;
  try {
    path = normalize(decodeURIComponent(url.pathname)).replace(/^(\.\.[/\\])+/, '');
  } catch {
    securityHeaders(res, false);
    res.statusCode = 400;
    return res.end('Bad request');
  }
  if (path === '/' || path === '\\') path = '/index.html';
  const file = join(ROOT, path);
  // containment check: path hasil resolve harus tetap di dalam ROOT (anti path traversal)
  const realRoot = realpathSync(ROOT);
  const realFile = existsSync(file) ? realpathSync(file) : '';
  if (realFile && !realFile.startsWith(realRoot + sep)) {
    securityHeaders(res, false);
    res.statusCode = 403;
    return res.end('Forbidden');
  }
  if (existsSync(file) && statSync(file).isFile()) return sendFile(res, file);

  // SPA fallback (termasuk /exam/... untuk app siswa).
  const fallback = join(ROOT, 'index.html');
  if (existsSync(fallback)) return sendFile(res, fallback);
  securityHeaders(res, false);
  res.statusCode = 404;
  res.end('Not found');
});

server.listen(PORT, HOST, () => console.log(`serving ${ROOT} on ${HOST}:${PORT} -> ${API_ORIGIN}`));

function shutdownTimeoutMs() {
  const legacy = process.env.SHUTDOWN_TIMEOUT_MS;
  if (legacy !== undefined && legacy.trim() !== '') {
    const value = Number(legacy);
    if (Number.isSafeInteger(value) && value > 0) return value;
    console.error('SHUTDOWN_TIMEOUT_MS harus berupa integer milidetik positif');
    process.exit(1);
  }
  // Runtime Go memakai SHUTDOWN_TIMEOUT=45s. Script standalone tidak mempunyai
  // tracker drain upload; timer ini hanya backstop overall server.close().
  const raw = (process.env.SHUTDOWN_TIMEOUT || '45s').trim();
  const match = /^(\d+(?:\.\d+)?)(ms|s|m|h)?$/.exec(raw);
  if (!match) {
    console.error('SHUTDOWN_TIMEOUT harus berupa durasi ms/s/m/h atau angka detik positif');
    process.exit(1);
  }
  const multiplier = { ms: 1, s: 1000, m: 60000, h: 3600000 }[match[2] || 's'];
  const value = Number(match[1]) * multiplier;
  if (!Number.isSafeInteger(value) || value <= 0) {
    console.error('SHUTDOWN_TIMEOUT harus menghasilkan integer milidetik positif');
    process.exit(1);
  }
  return value;
}

let shuttingDown = false;
function shutdown(signal) {
  if (shuttingDown) return;
  shuttingDown = true;
  console.log(`${signal} diterima; menutup server`);
  const forceExit = setTimeout(() => process.exit(1), shutdownTimeoutMs());
  forceExit.unref();
  server.close(() => {
    clearTimeout(forceExit);
    process.exit(0);
  });
}
process.on('SIGTERM', () => shutdown('SIGTERM'));
process.on('SIGINT', () => shutdown('SIGINT'));
