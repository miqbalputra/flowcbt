import test, { after, before } from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createHash } from 'node:crypto';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { createServer, request } from 'node:http';
import { createServer as createNetServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const STANDALONE_DEFAULT_BODY = 22 * 1024 * 1024; // P = 23068672 byte
const GO_DEFAULT_BODY = 21 * 1024 * 1024; // B = 22020096 byte
const MAX_BODY = STANDALONE_DEFAULT_BODY;
const CHUNK = 64 * 1024;
const STREAM_CHUNK = 1024 * 1024;
const LARGE_CHUNKS = 64;
const MULTIPART_CONTENT_TYPE = 'multipart/form-data; boundary=flowcbt-test';
const repoRoot = fileURLToPath(new URL('../../', import.meta.url));
const measureCases = new Map();
const upstreamRequests = [];

let upstream;
let upstreamPort;
let proxy;
let proxyPort;
let root;
let proxyOutput = '';
let hangProxy;
let hangProxyPort;
let hangProxyOutput = '';
const upstreamClosed = {
  header: false,
  upload: false,
  mediaUpload: false,
  json: false,
  partial: false,
  idle: false,
  heartbeat: false,
  session: false,
};
let echoSeenBytes = 0;
let firstChunkSeen = false;
let notifyFirstChunk = null;

function listen(server) {
  server.listen(0, '127.0.0.1');
  return once(server, 'listening').then(() => server.address().port);
}

function closeServer(server) {
  return new Promise((resolve) => {
    server.close(resolve);
    server.closeAllConnections();
  });
}

async function freePort() {
  const server = createNetServer();
  const port = await listen(server);
  await new Promise((resolve) => server.close(resolve));
  return port;
}

function largeChunk(index) {
  return Buffer.alloc(CHUNK, index % 251);
}

function measureCase(name) {
  if (!measureCases.has(name)) {
    measureCases.set(name, { requests: 0, bytes: 0, completed: 0, closed: 0 });
  }
  return measureCases.get(name);
}

before(async () => {
  upstream = createServer(async (req, res) => {
    let requestUrl;
    try {
      requestUrl = new URL(req.url, 'http://localhost');
    } catch {
      upstreamRequests.push({ method: req.method, url: req.url, path: '' });
      req.resume();
      res.writeHead(400).end();
      return;
    }
    const path = requestUrl.pathname;
    upstreamRequests.push({ method: req.method, url: req.url, path });
    const delayMs = Number(requestUrl.searchParams.get('delay') || 0);
    if (Number.isSafeInteger(delayMs) && delayMs > 0) {
      req.resume();
      const timer = setTimeout(() => {
        if (!res.destroyed && !res.writableEnded) {
          res.writeHead(200, { 'content-type': 'text/plain' });
          res.end('ok');
        }
      }, delayMs);
      res.on('close', () => clearTimeout(timer));
      return;
    }
    if (path === '/api/v1/measure') {
      const state = measureCase(requestUrl.searchParams.get('case') || 'default');
      state.requests += 1;
      let received = 0;
      req.on('data', (chunk) => {
        received += chunk.length;
        state.bytes += chunk.length;
      });
      req.on('end', () => {
        state.completed += 1;
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ received }));
      });
      req.on('error', () => {});
      res.on('error', () => {});
      res.on('close', () => { state.closed += 1; });
      return;
    }
    if (path === '/api/v1/fail-header') {
      req.resume();
      res.destroy();
      return;
    }
    if (path === '/api/v1/hang-header') {
      upstreamClosed.header = false;
      res.on('close', () => { upstreamClosed.header = true; });
      req.resume();
      return; // TCP diterima, tetapi header tidak pernah dikirim.
    }
    if (path === '/api/v1/hang-upload' || path === '/api/v1/media/hang') {
      const kind = path === '/api/v1/media/hang' ? 'mediaUpload' : 'upload';
      upstreamClosed[kind] = false;
      res.on('close', () => { upstreamClosed[kind] = true; });
      req.resume();
      return; // Upload diterima, tetapi request/response tidak pernah selesai.
    }
    if (path === '/api/v1/hang-json') {
      upstreamClosed.json = false;
      res.on('close', () => { upstreamClosed.json = true; });
      req.resume();
      return; // POST JSON ordinary diterima, tetapi header tidak pernah dikirim.
    }
    if (path === '/api/v1/partial') {
      upstreamClosed.partial = false;
      res.on('close', () => { upstreamClosed.partial = true; });
      res.writeHead(200, { 'content-type': 'application/octet-stream' });
      res.write('partial-');
      return; // Header dan chunk parsial sudah ada, lalu upstream stall.
    }
    if (path === '/api/v1/hang-sse') {
      upstreamClosed.idle = false;
      res.on('close', () => { upstreamClosed.idle = true; });
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.write('retry: 5000\n\n');
      return; // SSE header/chunk awal ada, heartbeat berikutnya tidak ada.
    }
    if (path === '/api/v1/heartbeat-sse' || path === '/api/v1/session-sse') {
      const kind = path.endsWith('heartbeat-sse') ? 'heartbeat' : 'session';
      upstreamClosed[kind] = false;
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.write('retry: 5000\n\n');
      const heartbeat = setInterval(() => {
        if (!res.destroyed && !res.writableEnded) res.write(': heartbeat\n\n');
      }, kind === 'heartbeat' ? 35 : 25);
      const stop = kind === 'heartbeat' ? setTimeout(() => clearInterval(heartbeat), 320) : null;
      res.on('close', () => {
        clearInterval(heartbeat);
        if (stop) clearTimeout(stop);
        upstreamClosed[kind] = true;
      });
      return;
    }
    if (path === '/api/v1/slow-normal') {
      setTimeout(() => {
        if (!res.destroyed && !res.writableEnded) {
          res.writeHead(200, { 'content-type': 'text/plain' });
          res.end('ok');
        }
      }, 50);
      return;
    }
    if (path === '/api/v1/echo' || path === '/api/v1/first') {
      let received = 0;
      req.on('data', (chunk) => {
        received += chunk.length;
        if (path === '/api/v1/echo') echoSeenBytes += chunk.length;
        if (path === '/api/v1/first' && !firstChunkSeen) {
          firstChunkSeen = true;
          if (notifyFirstChunk) notifyFirstChunk();
        }
      });
      req.on('end', () => {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ received }));
      });
      return;
    }
    if (path === '/api/v1/sse') {
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.write('retry: 5000\n\n');
      setTimeout(() => {
        res.write('event: snapshot\ndata: {"ok":true}\n\n');
        res.end();
      }, 150);
      return;
    }
    if (path === '/api/v1/large') {
      res.writeHead(200, { 'content-type': 'application/octet-stream' });
      try {
        for (let index = 0; index < LARGE_CHUNKS; index += 1) {
          if (!res.write(largeChunk(index))) await once(res, 'drain');
        }
        res.end();
      } catch {
        res.destroy();
      }
      return;
    }
    res.writeHead(404).end();
  });
  upstreamPort = await listen(upstream);

  root = await mkdtemp(join(tmpdir(), 'flowcbt-serve-web-'));
  await writeFile(join(root, 'index.html'), '<!doctype html><title>test</title>');
  proxyPort = await freePort();
  proxy = spawn(process.execPath, [join(repoRoot, 'scripts/serve-web.mjs')], {
    cwd: repoRoot,
    env: {
      ...process.env,
      ROOT: root,
      HOST: '127.0.0.1',
      PORT: String(proxyPort),
      API_ORIGIN: `http://127.0.0.1:${upstreamPort}`,
      HTTP_MAX_UPLOAD_BYTES: String(MAX_BODY),
      UPSTREAM_HEADER_TIMEOUT_MS: '2000',
      UPSTREAM_REQUEST_TIMEOUT_MS: '10000',
      UPSTREAM_UPLOAD_TIMEOUT_MS: '30000',
      UPSTREAM_EXTENDED_TIMEOUT_MS: '10000',
      SSE_IDLE_TIMEOUT_MS: '2000',
      SSE_SESSION_TIMEOUT_MS: '10000',
      SHUTDOWN_TIMEOUT_MS: '1000',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  proxy.stdout.on('data', (chunk) => { proxyOutput += chunk; });
  proxy.stderr.on('data', (chunk) => { proxyOutput += chunk; });

  await withTimeout(new Promise((resolve, reject) => {
    const onData = () => {
      if (proxyOutput.includes('serving ')) {
        clearInterval(poll);
        resolve();
      }
    };
    const poll = setInterval(onData, 20);
    onData();
    proxy.once('exit', (code) => {
      clearInterval(poll);
      reject(new Error(`proxy keluar lebih awal (${code}): ${proxyOutput}`));
    });
  }), 5000, 'proxy startup');

  // Proxy kedua memakai deadline pendek khusus untuk test hang. Proxy pertama
  // tetap longgar agar test 22 MiB dan backpressure tidak flaky.
  hangProxyPort = await freePort();
  hangProxy = spawn(process.execPath, [join(repoRoot, 'scripts/serve-web.mjs')], {
    cwd: repoRoot,
    env: {
      ...process.env,
      ROOT: root,
      HOST: '127.0.0.1',
      PORT: String(hangProxyPort),
      API_ORIGIN: `http://127.0.0.1:${upstreamPort}`,
      HTTP_MAX_UPLOAD_BYTES: String(MAX_BODY),
      UPSTREAM_HEADER_TIMEOUT_MS: '250',
      UPSTREAM_REQUEST_TIMEOUT_MS: '300',
      UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
      UPSTREAM_EXTENDED_TIMEOUT_MS: '1000',
      SSE_IDLE_TIMEOUT_MS: '140',
      SSE_SESSION_TIMEOUT_MS: '700',
      SHUTDOWN_TIMEOUT_MS: '1000',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  hangProxy.stdout.on('data', (chunk) => { hangProxyOutput += chunk; });
  hangProxy.stderr.on('data', (chunk) => { hangProxyOutput += chunk; });
  await withTimeout(new Promise((resolve, reject) => {
    const onData = () => {
      if (hangProxyOutput.includes('serving ')) {
        clearInterval(poll);
        resolve();
      }
    };
    const poll = setInterval(onData, 20);
    onData();
    hangProxy.once('exit', (code) => {
      clearInterval(poll);
      reject(new Error(`hang proxy keluar lebih awal (${code}): ${hangProxyOutput}`));
    });
  }), 5000, 'hang proxy startup');
});

async function stopProxy(child) {
  if (!child || child.exitCode !== null) return;
  const exited = once(child, 'exit');
  child.kill('SIGTERM');
  await Promise.race([exited, new Promise((resolve) => setTimeout(resolve, 2500))]);
  if (child.exitCode === null) child.kill('SIGKILL');
}

async function launchProxy(overrides = {}, unset = []) {
  const port = await freePort();
  const env = {
    ...process.env,
    ROOT: root,
    HOST: '127.0.0.1',
    PORT: String(port),
    API_ORIGIN: `http://127.0.0.1:${upstreamPort}`,
    UPSTREAM_HEADER_TIMEOUT_MS: '2000',
    UPSTREAM_REQUEST_TIMEOUT_MS: '10000',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '30000',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '10000',
    SSE_IDLE_TIMEOUT_MS: '2000',
    SSE_SESSION_TIMEOUT_MS: '10000',
    SHUTDOWN_TIMEOUT_MS: '1000',
    ...overrides,
  };
  for (const name of unset) delete env[name];
  const child = spawn(process.execPath, [join(repoRoot, 'scripts/serve-web.mjs')], {
    cwd: repoRoot,
    env,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let output = '';
  child.stdout.on('data', (chunk) => { output += chunk; });
  child.stderr.on('data', (chunk) => { output += chunk; });
  try {
    await withTimeout(new Promise((resolve, reject) => {
      const onData = () => {
        if (output.includes('serving ')) {
          clearInterval(poll);
          resolve();
        }
      };
      const poll = setInterval(onData, 20);
      onData();
      child.once('exit', (code) => {
        clearInterval(poll);
        reject(new Error(`proxy on-demand keluar lebih awal (${code}): ${output}`));
      });
    }), 5000, 'proxy on-demand startup');
  } catch (err) {
    await stopProxy(child);
    throw err;
  }
  return { child, port, output: () => output };
}

after(async () => {
  await stopProxy(proxy);
  await stopProxy(hangProxy);
  if (upstream) await closeServer(upstream);
  if (root) await rm(root, { recursive: true, force: true });
});

function withTimeout(promise, milliseconds, label) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error(`timeout: ${label}`)), milliseconds);
    }),
  ]).finally(() => clearTimeout(timer));
}

function delay(milliseconds) {
  return new Promise((resolve) => setTimeout(resolve, milliseconds));
}

function startRequest(path, method = 'GET', headers = {}, ignoreRequestErrors = false, port = proxyPort) {
  let resolveResponse;
  let rejectResponse;
  const response = new Promise((resolve, reject) => {
    resolveResponse = resolve;
    rejectResponse = reject;
  });
  // Tandai rejection sebagai ditangani bila request error mendahului response;
  // promise asli tetap dapat di-await oleh test.
  response.catch(() => {});
  const req = request({
    host: '127.0.0.1', port, path, method, headers, agent: false,
  }, resolveResponse);
  req.on('error', (err) => {
    if (!ignoreRequestErrors) rejectResponse(err);
  });
  return { req, response };
}

async function bodyBuffer(response) {
  const chunks = [];
  for await (const chunk of response) chunks.push(chunk);
  return Buffer.concat(chunks);
}

async function runTimedRequest(port, path, method = 'GET', json = false) {
  const headers = json ? { 'content-type': 'application/json', 'content-length': '2' } : {};
  const { req, response } = startRequest(path, method, headers, true, port);
  req.end(json ? '{}' : undefined);
  const res = await withTimeout(response, 2500, `response ${method} ${path}`);
  const body = await withTimeout(bodyBuffer(res), 2500, `body ${method} ${path}`);
  return { req, res, body: body.toString() };
}

async function waitForUpstreamClose(name) {
  await withTimeout((async () => {
    while (!upstreamClosed[name]) await new Promise((resolve) => setTimeout(resolve, 10));
  })(), 2000, `upstream ${name} tidak ditutup`);
}

async function readIteratorUntilClose(iterator) {
  let text = '';
  let error = null;
  try {
    for await (const chunk of { [Symbol.asyncIterator]: () => iterator }) text += chunk.toString();
  } catch (err) {
    error = err;
  }
  return { text, error };
}

function waitForRequestDrainOrClose(req) {
  return new Promise((resolve) => {
    let settled = false;
    const cleanup = () => {
      req.off('drain', onDrain);
      req.off('close', onClose);
      req.off('error', onError);
    };
    const finish = (event) => {
      if (settled) return;
      settled = true;
      cleanup();
      resolve(event);
    };
    const onDrain = () => finish('drain');
    const onClose = () => finish('close');
    const onError = () => finish('error');
    req.once('drain', onDrain);
    req.once('close', onClose);
    req.once('error', onError);
  });
}

async function streamRequestBody(req, total) {
  // Satu buffer 1 MiB dipakai berulang; whole body tidak pernah dialokasikan.
  const chunk = Buffer.alloc(Math.min(STREAM_CHUNK, total));
  let remaining = total;
  while (remaining > 0 && !req.destroyed && !req.writableEnded) {
    const size = Math.min(chunk.length, remaining);
    let accepted;
    try {
      accepted = req.write(chunk.subarray(0, size));
    } catch {
      return;
    }
    remaining -= size;
    if (!accepted) {
      const event = await waitForRequestDrainOrClose(req);
      if (event !== 'drain') return;
    }
  }
  if (!req.destroyed && !req.writableEnded) req.end();
}

async function runMeasure(port, name, total) {
  const state = measureCase(name);
  const { req, response } = startRequest(`/api/v1/measure?case=${encodeURIComponent(name)}`, 'POST', {
    'content-type': 'application/octet-stream',
  }, true, port);
  const sending = streamRequestBody(req, total);
  sending.catch(() => {});
  const res = await withTimeout(response, 20000, `response ${name}`);
  await sending;
  const raw = await bodyBuffer(res);
  let payload;
  try {
    payload = JSON.parse(raw.toString());
  } catch {
    payload = raw.toString();
  }
  return { res, payload, state };
}

async function waitForMeasureClosed(name) {
  await withTimeout((async () => {
    while (measureCase(name).closed === 0) {
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
  })(), 2000, `upstream measure ${name} tidak ditutup`);
}

async function assertForwardedMeasure(port, name, total) {
  const result = await runMeasure(port, name, total);
  assert.equal(result.res.statusCode, 200, `${name}: ${JSON.stringify(result.payload)}`);
  assert.deepEqual(result.payload, { received: total });
  assert.equal(result.state.completed, 1);
  assert.equal(result.state.bytes, total);
}

async function assertLocalRejectedMeasure(port, name, total, limit) {
  const result = await runMeasure(port, name, total);
  assert.equal(result.res.statusCode, 413, `${name}: ${JSON.stringify(result.payload)}`);
  assert.equal(result.payload.error.code, 'PAYLOAD_TOO_LARGE');
  await waitForMeasureClosed(name);
  // Upstream measure hanya pernah menghasilkan 200. 413 + completed=0
  // membuktikan response lokal proxy, bukan response dari upstream.
  assert.equal(result.state.completed, 0);
  assert.ok(result.state.bytes <= limit, `${name}: upstream menerima ${result.state.bytes} > ${limit}`);
}

async function exerciseFallbackDefault(port, prefix) {
  await assertForwardedMeasure(port, `${prefix}-exact-p`, STANDALONE_DEFAULT_BODY);
  await assertForwardedMeasure(port, `${prefix}-go-b-plus-one`, GO_DEFAULT_BODY + 1);
  await assertLocalRejectedMeasure(port, `${prefix}-over-p`, STANDALONE_DEFAULT_BODY + 1, STANDALONE_DEFAULT_BODY);
}

async function assertGetHeadBodyRejected(method, framing, total) {
  const name = `${method.toLowerCase()}-${framing}-${total}`;
  const state = measureCase(name);
  const headers = framing === 'declared'
    ? { 'content-length': String(total) }
    : { 'content-type': 'application/octet-stream', 'transfer-encoding': 'chunked' };
  const { req, response } = startRequest(`/api/v1/measure?case=${encodeURIComponent(name)}`, method, headers, true);
  // Kontrak zero-body boleh memutus klien sebelum seluruh total terkirim.
  // Helper tetap mencoba streaming total tersebut agar declared dan chunked
  // sama-sama melewati path jaringan nyata, tanpa whole-body allocation.
  const sending = streamRequestBody(req, total);
  sending.catch(() => {});
  try {
    const res = await withTimeout(response, 5000, `${method} ${framing} ${total}`);
    assert.equal(res.statusCode, 413);
    assert.equal(res.headers.connection, 'close');
    const raw = await withTimeout(bodyBuffer(res), 5000, `body response ${name}`);
    if (method === 'HEAD') {
      assert.equal(raw.length, 0, 'response HEAD tidak boleh mempunyai body');
    } else {
      const payload = JSON.parse(raw.toString());
      assert.equal(payload.error.code, 'PAYLOAD_TOO_LARGE');
    }
  } finally {
    req.destroy();
    await withTimeout(sending.catch(() => {}), 5000, `cleanup client ${name}`);
  }
  // Beri kesempatan bila ada upstream yang terlanjur dibuat secara asinkron.
  await delay(75);
  assert.equal(state.requests, 0, `${name}: upstream tidak boleh menerima request`);
  assert.equal(state.bytes, 0, `${name}: upstream tidak boleh menerima body`);
  assert.equal(state.completed, 0);
}

test('request di-stream sebelum klien selesai dan body tetap utuh', { timeout: 10000 }, async () => {
  firstChunkSeen = false;
  const firstChunk = new Promise((resolve) => { notifyFirstChunk = resolve; });
  const { req, response } = startRequest('/api/v1/first', 'POST', {
    'content-type': 'application/octet-stream',
  });
  req.write(Buffer.alloc(CHUNK, 1));
  // Bila proxy men-buffer whole upload, upstream tidak akan melihat chunk ini
  // sebelum req.end dan test ini timeout.
  await withTimeout(firstChunk, 2000, 'chunk pertama diterima upstream');
  req.write(Buffer.alloc(CHUNK, 2));
  req.end();
  const res = await withTimeout(response, 3000, 'response upload');
  assert.equal(res.statusCode, 200);
  assert.deepEqual(JSON.parse((await bodyBuffer(res)).toString()), { received: CHUNK * 2 });
});

test('limit request tepat 22 MiB diterima dan kelebihan ditolak 413', { timeout: 30000 }, async () => {
  const exact = startRequest('/api/v1/echo', 'POST', {
    'content-type': 'application/octet-stream',
    'content-length': String(MAX_BODY),
  });
  for (let index = 0; index < MAX_BODY / CHUNK; index += 1) {
    if (!exact.req.write(Buffer.alloc(CHUNK, 3))) await once(exact.req, 'drain');
  }
  exact.req.end();
  const exactResponse = await withTimeout(exact.response, 10000, 'upload tepat 22 MiB');
  assert.equal(exactResponse.statusCode, 200);
  assert.deepEqual(JSON.parse((await bodyBuffer(exactResponse)).toString()), { received: MAX_BODY });

  // Deklarasi Content-Length besar ditolak sebelum koneksi upstream dibuat.
  const declared = startRequest('/api/v1/echo', 'POST', {
    'content-length': String(MAX_BODY + 1),
  }, true);
  declared.req.end(Buffer.alloc(1));
  const declaredResponse = await withTimeout(declared.response, 3000, 'Content-Length berlebih');
  assert.equal(declaredResponse.statusCode, 413);
  await bodyBuffer(declaredResponse);

  // Tanpa Content-Length, penghitung chunk tetap menegakkan batas yang sama.
  echoSeenBytes = 0;
  const chunked = startRequest('/api/v1/echo', 'POST', {
    'content-type': 'application/octet-stream',
  }, true);
  for (let index = 0; index <= MAX_BODY / CHUNK; index += 1) {
    chunked.req.write(Buffer.alloc(CHUNK, 4));
  }
  chunked.req.end();
  const chunkedResponse = await withTimeout(chunked.response, 10000, 'chunked berlebih');
  assert.equal(chunkedResponse.statusCode, 413);
  await bodyBuffer(chunkedResponse);
  assert.ok(echoSeenBytes <= MAX_BODY, `upstream menerima ${echoSeenBytes} byte melebihi limit`);
  chunked.req.destroy();
});

test('SSE diteruskan incremental bukan setelah response upstream selesai', { timeout: 5000 }, async () => {
  const { req, response } = startRequest('/api/v1/sse');
  req.end();
  const res = await withTimeout(response, 2000, 'header SSE');
  assert.equal(res.statusCode, 200);
  assert.match(res.headers['content-type'], /text\/event-stream/);
  const iterator = res[Symbol.asyncIterator]();
  const first = await withTimeout(iterator.next(), 1000, 'chunk SSE pertama');
  assert.equal(first.done, false);
  assert.match(first.value.toString(), /retry: 5000/);
  let rest = '';
  for await (const chunk of { [Symbol.asyncIterator]: () => iterator }) rest += chunk.toString();
  assert.match(rest, /event: snapshot/);
  assert.match(rest, /"ok":true/);
});

test('response besar tetap utuh saat klien lambat dan res.write backpressure', { timeout: 10000 }, async () => {
  const { req, response } = startRequest('/api/v1/large');
  req.end();
  const res = await withTimeout(response, 2000, 'header response besar');
  assert.equal(res.statusCode, 200);
  res.pause();
  await new Promise((resolve) => setTimeout(resolve, 150));

  const hash = createHash('sha256');
  let received = 0;
  for await (const chunk of res) {
    received += chunk.length;
    hash.update(chunk);
  }
  const expected = createHash('sha256');
  for (let index = 0; index < LARGE_CHUNKS; index += 1) expected.update(largeChunk(index));
  assert.equal(received, CHUNK * LARGE_CHUNKS);
  assert.equal(hash.digest('hex'), expected.digest('hex'));
});

test('kontrol request normal selesai sebelum deadline', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/slow-normal', 'GET', {}, false, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'response normal kontrol');
  assert.equal(res.statusCode, 200);
  assert.equal((await bodyBuffer(res)).toString(), 'ok');
});

test('upstream putus sebelum header menghasilkan 502', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/fail-header', 'GET', {}, true, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'response 502');
  assert.equal(res.statusCode, 502);
  const payload = JSON.parse((await bodyBuffer(res)).toString());
  assert.equal(payload.error.code, 'BAD_GATEWAY');
});

test('header upstream hang menghasilkan 504 dan menutup socket upstream', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/hang-header', 'GET', {}, true, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'response header timeout');
  assert.equal(res.statusCode, 504);
  const payload = JSON.parse((await bodyBuffer(res)).toString());
  assert.equal(payload.error.code, 'UPSTREAM_HEADER_TIMEOUT');
  await waitForUpstreamClose('header');
});

test('upload yang stall menghasilkan 504 dan menutup socket upstream', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/hang-upload', 'POST', {
    // Fixture upload harus benar-benar masuk ClassUpload setelah klasifikasi
    // ordinary JSON diperbaiki; octet-stream pada path ordinary bukan upload.
    'content-type': MULTIPART_CONTENT_TYPE,
  }, true, hangProxyPort);
  req.write(Buffer.alloc(1024, 7));
  // Sengaja tidak req.end(): total upload deadline harus memutus wait ini.
  const res = await withTimeout(response, 1500, 'response upload timeout');
  assert.equal(res.statusCode, 504);
  const payload = JSON.parse((await bodyBuffer(res)).toString());
  assert.equal(payload.error.code, 'UPSTREAM_UPLOAD_TIMEOUT');
  req.destroy();
  await waitForUpstreamClose('upload');
});

test('header timeout upload mulai setelah body selesai', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/hang-upload', 'POST', {
    'content-type': MULTIPART_CONTENT_TYPE,
  }, true, hangProxyPort);
  req.end(Buffer.alloc(1024, 8));
  const res = await withTimeout(response, 1500, 'header setelah upload');
  assert.equal(res.statusCode, 504);
  const payload = JSON.parse((await bodyBuffer(res)).toString());
  assert.equal(payload.error.code, 'UPSTREAM_HEADER_TIMEOUT');
  await waitForUpstreamClose('upload');
});

test('timeout setelah partial response menghancurkan stream tanpa JSON tambahan', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/partial', 'GET', {}, true, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'header partial');
  assert.equal(res.statusCode, 200);
  const iterator = res[Symbol.asyncIterator]();
  const first = await withTimeout(iterator.next(), 1000, 'chunk partial');
  assert.equal(first.done, false);
  assert.match(first.value.toString(), /partial-/);
  const result = await withTimeout(readIteratorUntilClose(iterator), 2000, 'penutupan partial');
  assert.ok(result.error || res.destroyed, 'partial response harus di-destroy');
  assert.doesNotMatch(result.text, /BAD_GATEWAY|UPSTREAM_REQUEST_TIMEOUT|"error"/);
  await waitForUpstreamClose('partial');
});

test('SSE idle tanpa heartbeat di-destroy setelah deadline', { timeout: 3000 }, async () => {
  const { req, response } = startRequest('/api/v1/hang-sse', 'GET', {}, true, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'header SSE idle');
  assert.equal(res.statusCode, 200);
  assert.match(res.headers['content-type'], /text\/event-stream/);
  const iterator = res[Symbol.asyncIterator]();
  const first = await withTimeout(iterator.next(), 1000, 'chunk awal SSE idle');
  assert.equal(first.done, false);
  assert.match(first.value.toString(), /retry: 5000/);
  const started = Date.now();
  const result = await withTimeout(readIteratorUntilClose(iterator), 2000, 'idle SSE timeout');
  const elapsed = Date.now() - started;
  assert.ok(elapsed >= 80 && elapsed < 1500, `idle deadline tidak diterapkan: ${elapsed}ms`);
  assert.ok(result.error || res.destroyed, 'SSE idle harus di-destroy');
  assert.doesNotMatch(result.text, /SSE_IDLE_TIMEOUT|"error"/);
  await waitForUpstreamClose('idle');
});

test('heartbeat SSE mereset idle deadline sampai heartbeat berhenti', { timeout: 4000 }, async () => {
  const { req, response } = startRequest('/api/v1/heartbeat-sse', 'GET', {}, true, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'header SSE heartbeat');
  assert.equal(res.statusCode, 200);
  const iterator = res[Symbol.asyncIterator]();
  const first = await withTimeout(iterator.next(), 1000, 'chunk awal heartbeat');
  assert.equal(first.done, false);
  const started = Date.now();
  const result = await withTimeout(readIteratorUntilClose(iterator), 2500, 'stream heartbeat');
  const elapsed = Date.now() - started;
  const heartbeats = (result.text.match(/: heartbeat/g) || []).length;
  // Upstream berhenti setelah 320ms (>2x idle 140ms). Tanpa reset, stream
  // sudah putus sekitar 140ms dan assertion elapsed/heartbeat ini gagal.
  assert.ok(elapsed >= 280, `heartbeat tidak mereset idle: ${elapsed}ms`);
  assert.ok(heartbeats >= 5, `heartbeat diteruskan hanya ${heartbeats}x`);
  assert.ok(result.error || res.destroyed, 'stream harus ditutup setelah heartbeat berhenti');
  await waitForUpstreamClose('heartbeat');
});

test('session cap SSE tetap memutus walaupun heartbeat aktif', { timeout: 4000 }, async () => {
  const { req, response } = startRequest('/api/v1/session-sse', 'GET', {}, true, hangProxyPort);
  req.end();
  const res = await withTimeout(response, 1500, 'header SSE session');
  assert.equal(res.statusCode, 200);
  const iterator = res[Symbol.asyncIterator]();
  const first = await withTimeout(iterator.next(), 1000, 'chunk awal session');
  assert.equal(first.done, false);
  const started = Date.now();
  const result = await withTimeout(readIteratorUntilClose(iterator), 2500, 'session cap SSE');
  const elapsed = Date.now() - started;
  const heartbeats = (result.text.match(/: heartbeat/g) || []).length;
  assert.ok(elapsed >= 550 && elapsed < 2000, `session cap tidak diterapkan: ${elapsed}ms`);
  assert.ok(heartbeats >= 5, 'heartbeat kontrol session tidak diteruskan');
  assert.ok(result.error || res.destroyed, 'session cap harus menghancurkan SSE');
  await waitForUpstreamClose('session');
});

test('fallback default saat HTTP_MAX_UPLOAD_BYTES dihapus', { timeout: 60000 }, async () => {
  const instance = await launchProxy({}, ['HTTP_MAX_UPLOAD_BYTES']);
  try {
    await exerciseFallbackDefault(instance.port, 'unset');
  } finally {
    await stopProxy(instance.child);
  }
});

test('fallback default saat HTTP_MAX_UPLOAD_BYTES dikosongkan', { timeout: 60000 }, async () => {
  const instance = await launchProxy({ HTTP_MAX_UPLOAD_BYTES: '' });
  try {
    await exerciseFallbackDefault(instance.port, 'empty');
  } finally {
    await stopProxy(instance.child);
  }
});

test('override HTTP_MAX_UPLOAD_BYTES=B menolak B+1 lokal', { timeout: 60000 }, async () => {
  const instance = await launchProxy({
    HTTP_MAX_UPLOAD_BYTES: String(GO_DEFAULT_BODY),
  });
  try {
    await assertLocalRejectedMeasure(
      instance.port,
      'override-b-plus-one',
      GO_DEFAULT_BODY + 1,
      GO_DEFAULT_BODY,
    );
  } finally {
    await stopProxy(instance.child);
  }
});

test('POST JSON ordinary memakai request timeout bukan upload timeout', { timeout: 5000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1200',
    UPSTREAM_REQUEST_TIMEOUT_MS: '120',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
  });
  try {
    const { req, response } = startRequest('/api/v1/hang-json', 'POST', {
      'content-type': 'application/json',
      'content-length': '2',
    }, true, instance.port);
    req.end('{}');
    const res = await withTimeout(response, 1800, 'POST JSON ordinary timeout');
    assert.equal(res.statusCode, 504);
    const payload = JSON.parse((await bodyBuffer(res)).toString());
    // Bug lama memilih upload=hasBody dan menghasilkan UPSTREAM_UPLOAD_TIMEOUT
    // pada 500ms. Header 1200ms sengaja lebih lambat agar kode itu terlihat.
    assert.equal(payload.error.code, 'UPSTREAM_REQUEST_TIMEOUT');
  } finally {
    await stopProxy(instance.child);
  }
});

test('header timer upload benar-benar menunggu body selesai', { timeout: 6000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '200',
    UPSTREAM_REQUEST_TIMEOUT_MS: '150',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '5000',
  });
  try {
    const { req, response } = startRequest('/api/v1/media/hang', 'POST', {
      // Path /media membuat request ini upload walaupun Content-Type bukan multipart.
      'content-type': 'application/octet-stream',
    }, true, instance.port);
    try {
      let responseSettled = false;
      response.then(() => { responseSettled = true; }, () => { responseSettled = true; });
      req.write(Buffer.alloc(1024, 8));
      // Lebih lama daripada header 200ms dan request ordinary 150ms. Keduanya
      // akan bocor sebagai response sebelum req.end bila timing/class salah.
      await delay(450);
      assert.equal(responseSettled, false, 'upload dipotong sebelum body selesai');
      const endedAt = Date.now();
      req.end();
      const res = await withTimeout(response, 1800, 'header setelah body upload yang ditahan');
      const elapsed = Date.now() - endedAt;
      assert.equal(res.statusCode, 504);
      const payload = JSON.parse((await bodyBuffer(res)).toString());
      assert.equal(payload.error.code, 'UPSTREAM_HEADER_TIMEOUT');
      assert.ok(elapsed >= 100 && elapsed < 1500, `budget header setelah req.end tidak tepat: ${elapsed}ms`);
    } finally {
      req.destroy();
    }
  } finally {
    await stopProxy(instance.child);
  }
});

test('GET declared body B+1/P+1 ditolak lokal sebelum upstream', { timeout: 60000 }, async () => {
  for (const total of [GO_DEFAULT_BODY + 1, STANDALONE_DEFAULT_BODY + 1]) {
    await assertGetHeadBodyRejected('GET', 'declared', total);
  }
});

test('GET chunked body B+1/P+1 ditolak lokal sebelum upstream', { timeout: 60000 }, async () => {
  for (const total of [GO_DEFAULT_BODY + 1, STANDALONE_DEFAULT_BODY + 1]) {
    await assertGetHeadBodyRejected('GET', 'chunked', total);
  }
});

test('HEAD declared body B+1/P+1 ditolak lokal sebelum upstream', { timeout: 60000 }, async () => {
  for (const total of [GO_DEFAULT_BODY + 1, STANDALONE_DEFAULT_BODY + 1]) {
    await assertGetHeadBodyRejected('HEAD', 'declared', total);
  }
});

test('HEAD chunked body B+1/P+1 ditolak lokal sebelum upstream', { timeout: 60000 }, async () => {
  for (const total of [GO_DEFAULT_BODY + 1, STANDALONE_DEFAULT_BODY + 1]) {
    await assertGetHeadBodyRejected('HEAD', 'chunked', total);
  }
});

test('GET/HEAD normal tanpa body tetap diteruskan', { timeout: 10000 }, async () => {
  for (const method of ['GET', 'HEAD']) {
    for (const [suffix, headers] of [['framingless', {}], ['zero', { 'content-length': '0' }]]) {
      const name = `normal-${method.toLowerCase()}-${suffix}`;
      const state = measureCase(name);
      const { req, response } = startRequest(`/api/v1/measure?case=${name}`, method, headers);
      req.end();
      const res = await withTimeout(response, 3000, `${method} normal tanpa body ${suffix}`);
      assert.equal(res.statusCode, 200);
      await bodyBuffer(res);
      assert.equal(state.requests, 1);
      assert.equal(state.bytes, 0);
      assert.equal(state.completed, 1);
    }
  }
});

test('encoded import path memakai upload class dan req.url asli diteruskan', { timeout: 5000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1000',
    UPSTREAM_REQUEST_TIMEOUT_MS: '100',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '400',
  });
  const rawPath = '/api/v1/students/%69mport/commit?delay=200';
  try {
    const started = Date.now();
    const { res, body } = await runTimedRequest(instance.port, rawPath, 'POST', true);
    const elapsed = Date.now() - started;
    assert.equal(res.statusCode, 200, body);
    assert.equal(body, 'ok');
    assert.ok(elapsed >= 150, `upstream tidak ditahan 200ms: ${elapsed}ms`);
    // Dekode hanya boleh memengaruhi class. Upstream harus tetap menerima
    // percent-encoding dan query persis seperti request klien.
    assert.ok(upstreamRequests.some((entry) => entry.method === 'POST' && entry.url === rawPath),
      `req.url asli tidak diteruskan: ${JSON.stringify(upstreamRequests.slice(-3))}`);
  } finally {
    await stopProxy(instance.child);
  }
});

test('POST JSON ordinary literal tetap memakai request timeout', { timeout: 5000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1000',
    UPSTREAM_REQUEST_TIMEOUT_MS: '100',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '400',
  });
  try {
    const { res, body } = await runTimedRequest(instance.port, '/api/v1/students/list?delay=200', 'POST', true);
    assert.equal(res.statusCode, 504, body);
    assert.equal(JSON.parse(body).error.code, 'UPSTREAM_REQUEST_TIMEOUT');
  } finally {
    await stopProxy(instance.child);
  }
});

test('malformed path encoding ditolak 400 sebelum upstream', { timeout: 5000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1000',
    UPSTREAM_REQUEST_TIMEOUT_MS: '100',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '400',
  });
  const rawPath = '/api/v1/students/%ZZ/commit?delay=200';
  try {
    const before = upstreamRequests.filter((entry) => entry.url === rawPath).length;
    const { res, body } = await runTimedRequest(instance.port, rawPath, 'POST', true);
    // Beri kesempatan bila implementasi yang salah meneruskan request secara
    // asinkron; upstream delayed route akan mencatatnya.
    await delay(250);
    assert.equal(upstreamRequests.filter((entry) => entry.url === rawPath).length, before,
      'malformed encoding mencapai upstream');
    assert.equal(res.statusCode, 400, body);
    assert.equal(JSON.parse(body).error.code, 'BAD_REQUEST');
  } finally {
    await stopProxy(instance.child);
  }
});

test('route extended export dan item-analysis memakai budget extended', { timeout: 7000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1000',
    UPSTREAM_REQUEST_TIMEOUT_MS: '100',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '400',
  });
  try {
    for (const path of ['/api/v1/reports/export?delay=200', '/api/v1/item-analysis?delay=200']) {
      const started = Date.now();
      const { res, body } = await runTimedRequest(instance.port, path);
      assert.equal(res.statusCode, 200, body);
      assert.equal(body, 'ok');
      assert.ok(Date.now() - started >= 150, `${path} tidak menunggu upstream 200ms`);
    }
    const ordinary = await runTimedRequest(instance.port, '/api/v1/ordinary?delay=200');
    assert.equal(ordinary.res.statusCode, 504, ordinary.body);
    assert.equal(JSON.parse(ordinary.body).error.code, 'UPSTREAM_REQUEST_TIMEOUT');
  } finally {
    await stopProxy(instance.child);
  }
});

test('route extended yang melebihi budget tetap dipotong', { timeout: 5000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1000',
    UPSTREAM_REQUEST_TIMEOUT_MS: '100',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '500',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '400',
  });
  try {
    const started = Date.now();
    const { res, body } = await runTimedRequest(instance.port, '/api/v1/export?delay=700');
    const elapsed = Date.now() - started;
    assert.equal(res.statusCode, 504, body);
    assert.equal(JSON.parse(body).error.code, 'UPSTREAM_EXTENDED_TIMEOUT');
    assert.ok(elapsed >= 250 && elapsed < 1500, `extended deadline tidak diterapkan: ${elapsed}ms`);
  } finally {
    await stopProxy(instance.child);
  }
});

test('upload class mengambil prioritas atas extended', { timeout: 5000 }, async () => {
  const instance = await launchProxy({
    UPSTREAM_HEADER_TIMEOUT_MS: '1500',
    UPSTREAM_REQUEST_TIMEOUT_MS: '100',
    UPSTREAM_UPLOAD_TIMEOUT_MS: '1000',
    UPSTREAM_EXTENDED_TIMEOUT_MS: '300',
  });
  try {
    const started = Date.now();
    const { res, body } = await runTimedRequest(instance.port, '/api/v1/import/export?delay=500', 'POST', true);
    assert.equal(res.statusCode, 200, body);
    assert.equal(body, 'ok');
    assert.ok(Date.now() - started >= 400, 'prioritas upload tidak menunggu upstream delayed');
  } finally {
    await stopProxy(instance.child);
  }
});
