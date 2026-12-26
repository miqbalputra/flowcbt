// Helper bersama audit browser frontend (a11y & keyboard/zoom).
import { spawn } from 'node:child_process'
import net from 'node:net'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

export const FRONTEND_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
export const API_ORIGIN = (process.env.AUDIT_API || 'http://127.0.0.1:8080/api/v1').replace(/\/+$/, '')

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer()
    server.on('error', reject)
    server.listen(0, '127.0.0.1', () => {
      const address = server.address()
      server.close(() => resolve(address.port))
    })
  })
}

async function waitFor(url, timeoutMs = 30000) {
  const started = Date.now()
  while (Date.now() - started < timeoutMs) {
    try {
      const res = await fetch(url, { signal: AbortSignal.timeout(1500) })
      if (res.status < 500) return
    } catch { /* belum siap */ }
    await new Promise(resolve => setTimeout(resolve, 250))
  }
  throw new Error(`Server tidak siap dalam ${timeoutMs}ms: ${url}`)
}

/** Menyediakan BASE URL. Jika AUDIT_BASE tidak diset, jalankan Vite dev lokal. */
export async function startApp() {
  if (process.env.AUDIT_BASE) {
    await waitFor(process.env.AUDIT_BASE + '/login')
    return { base: process.env.AUDIT_BASE, stop: async () => {} }
  }
  const port = await freePort()
  const viteBin = path.join(FRONTEND_ROOT, 'node_modules', '.bin', 'vite')
  const child = spawn(viteBin, ['--host', '127.0.0.1', '--port', String(port), '--strictPort'], {
    cwd: FRONTEND_ROOT,
    env: { ...process.env },
    stdio: 'ignore',
  })
  const base = `http://127.0.0.1:${port}`
  try {
    await waitFor(base + '/login')
  } catch (err) {
    child.kill('SIGTERM')
    throw err
  }
  return {
    base,
    stop: async () => {
      child.kill('SIGTERM')
      await new Promise(resolve => setTimeout(resolve, 150))
    },
  }
}

export async function apiGet(pathname, token) {
  const res = await fetch(API_ORIGIN + pathname, {
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  })
  if (!res.ok) return null
  return res.json().catch(() => null)
}

export async function apiLoginStaff(email, password) {
  const res = await fetch(API_ORIGIN + '/auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email, password }),
  })
  if (!res.ok) return null
  return res.json().catch(() => null)
}

export async function apiLoginStudent(username, password) {
  const res = await fetch(API_ORIGIN + '/student/auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
  })
  if (!res.ok) return null
  return res.json().catch(() => null)
}

export const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
