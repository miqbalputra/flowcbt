// Klien API terpusat (semua akses jaringan lewat sini — konvensi PRD 18.7).
// Access token di memori; REFRESH token hanya sebagai cookie httpOnly dari server
// (tidak disimpan di localStorage — anti XSS). fetch gagal 401 → refresh sekali
// (single-flight, via cookie) → ulangi request asli sekali.
import React from 'react';
import { useMutation, useQuery, useQueryClient, QueryClient, QueryCache, QueryClientProvider } from '@tanstack/react-query';
import { Card, Badge, useToast, SkeletonList } from '@flowcbt/ui';

const BASE = (import.meta as any).env?.VITE_API_BASE || '/api/v1';
const REFRESH_KEY = 'flowcbt-refresh'; // legacy: hanya dibaca untuk migrasi, tidak ditulis lagi

let accessToken: string | null = null;
export function setAccessToken(t: string | null) { accessToken = t; }
export function getAccessToken() { return accessToken; }

// Legacy: bila versi lama menyimpan refresh token di localStorage, kembalikan untuk
// dikirim sebagai fallback body (server tetap memprioritaskan cookie httpOnly).
export function getRefreshToken(): string | null {
  try { return localStorage.getItem(REFRESH_KEY); } catch { return null; }
}
// Jangan lagi menyimpan refresh token ke localStorage — cukup bersihkan nilai lama.
export function setRefreshToken(_t: string | null) {
  try { localStorage.removeItem(REFRESH_KEY); } catch { /* abaikan */ }
}

// Marker non-httpOnly dari server: menandakan ada sesi refresh aktif di cookie.
export function hasSession(): boolean {
  try { return document.cookie.includes('flowcbt_sess='); } catch { return false; }
}
function clearLegacyRefresh() {
  try { localStorage.removeItem(REFRESH_KEY); } catch { /* abaikan */ }
}

export interface ApiError { code: string; message: string; details?: unknown }

// ---- Rotasi refresh token (single-flight) ----
let refreshPromise: Promise<boolean> | null = null;

function parseErr(res: Response, text: string): ApiError {
  let json: any = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = text; }
  return json?.error || { code: 'HTTP_' + res.status, message: String(json || res.statusText) };
}

async function refreshOnce(): Promise<boolean> {
  if (!refreshPromise) {
    refreshPromise = (async () => {
      // Terutama dari cookie httpOnly (credentials same-origin); token lama di
      // localStorage hanya sebagai fallback body untuk migrasi klien lama.
      const legacy = getRefreshToken();
      try {
        const res = await fetch(BASE + '/auth/refresh', {
          method: 'POST',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(legacy ? { refresh_token: legacy } : {}),
        });
        const text = await res.text();
        if (!res.ok) {
          // refresh ditolak (reuse/expired) → sesi benar-benar berakhir
          accessToken = null;
          clearLegacyRefresh();
          window.dispatchEvent(new CustomEvent(SESSION_END_EVENT));
          return false;
        }
        let json: any = null;
        try { json = text ? JSON.parse(text) : null; } catch { json = text; }
        const tokens = json?.data?.tokens ?? json?.tokens;
        accessToken = tokens?.access_token ?? null;
        clearLegacyRefresh();
        return !!accessToken;
      } catch {
        return false; // offline: jangan buang sesi, coba lagi nanti
      }
    })();
  }
  try {
    return await refreshPromise;
  } finally {
    refreshPromise = null;
  }
}

export type ApiOpts = { token?: boolean; headers?: Record<string, string>; raw?: boolean };

async function rawFetch(method: string, path: string, body?: unknown, opts: ApiOpts = {}, retried = false): Promise<Response> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', ...(opts.headers || {}) };
  if (opts.token !== false && !accessToken && (hasSession() || getRefreshToken()) && !retried) {
    await refreshOnce();
  }
  if (opts.token !== false && accessToken) headers['Authorization'] = 'Bearer ' + accessToken;
  let res: Response;
  try {
    res = await fetch(BASE + path, {
      method,
      headers,
      credentials: 'same-origin', // cookie httpOnly refresh ikut terkirim
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch (err) {
    // jaringan gagal/offline → lempar sebagai ApiError OFFLINE yang konsisten
    throw { code: 'OFFLINE', message: 'Tidak ada koneksi. Periksa jaringan Anda lalu coba lagi.' } as ApiError;
  }
  if (res.status === 401 && opts.token !== false && (hasSession() || getRefreshToken()) && !retried) {
    // 401: coba refresh lalu ulangi request asli sekali (interceptor)
    const ok = await refreshOnce();
    if (ok) return rawFetch(method, path, body, opts, true);
  }
  return res;
}

export async function api<T>(method: string, path: string, body?: unknown, opts: ApiOpts = {}): Promise<T> {
  const res = await rawFetch(method, path, body, opts);
  const text = await res.text();
  if (!res.ok) throw parseErr(res, text);
  let json: any = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = text; }
  return (json?.data !== undefined ? json.data : json) as T;
}

// Pulihkan sesi saat aplikasi dibuka: bila ada sesi (cookie marker / legacy token),
// tukar ke access token (rotasi) sebelum render pertama. Aman saat offline.
export async function restoreSession(): Promise<boolean> {
  if (accessToken) return true;
  if (!hasSession() && !getRefreshToken()) return false;
  return refreshOnce();
}

// Unduh file endpoint export laporan/template (H-9): <a href> tidak membawa Bearer token
// sehingga selalu 401 — unduh via fetch ber-token lalu simpan sebagai blob.
export async function apiDownload(path: string, filename: string): Promise<void> {
  const res = await rawFetch('GET', path);
  if (!res.ok) {
    const text = await res.text();
    throw parseErr(res, text);
  }
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000); // tunda agar download tidak terputus
}

// Logout gabungan: revoke refresh token di server via cookie (idempoten) lalu
// bersihkan klien. Body refresh_token legacy tetap dikirim sebagai fallback.
export async function logout() {
  const rt = getRefreshToken();
  await api('POST', '/auth/logout', rt ? { refresh_token: rt } : {}, { token: false }).catch(() => {});
  accessToken = null;
  clearLegacyRefresh();
}

// SESSION_END_EVENT: dipancarkan saat refresh ditolak server (sesi berakhir) —
// app mendengarkan event ini untuk redirect ke /login (D3/Y3).
export const SESSION_END_EVENT = 'flowcbt:session-end';

export function useApiQuery<T>(key: unknown[], path: string, opts: { enabled?: boolean } = {}) {
  return useQuery<T>({ queryKey: key, queryFn: () => api<T>('GET', path), enabled: opts.enabled !== false });
}

// ---- Server-side pagination (Y2): endpoint list mendukung limit/offset + header X-Total-Count ----
export interface Page<T> { items: T[]; total: number; limit: number; offset: number }
export async function apiPage<T>(path: string, params: { limit?: number; offset?: number } & Record<string, unknown> = {}): Promise<Page<T>> {
  const usp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== '') usp.set(k, String(v));
  }
  const qs = usp.toString();
  const res = await rawFetch('GET', path + (qs ? '?' + qs : ''));
  const text = await res.text();
  if (!res.ok) throw parseErr(res, text);
  let json: any = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = text; }
  const items = (json?.data !== undefined ? json.data : json) as T[];
  const total = Number(res.headers.get('X-Total-Count') || String(items.length));
  return { items, total, limit: params.limit ?? items.length, offset: params.offset ?? 0 };
}
export function useApiPage<T>(key: unknown[], path: string, params: { limit: number; offset: number } & Record<string, unknown>) {
  return useQuery<Page<T>>({ queryKey: [...key, params], queryFn: () => apiPage<T>(path, params) });
}

export function useApiMutation<T, V>(fn: (v: V) => Promise<T>) {
  const qc = useQueryClient();
  return useMutation({ mutationFn: fn, onSettled: () => qc.invalidateQueries() });
}

export const QUERY_ERR_EVENT = 'flowcbt:query-error';

export function makeQueryClient() {
  return new QueryClient({
    queryCache: new QueryCache({
      // error query diberitahukan global (toast), kecuali 401 (interceptor/sesi menanganinya)
      onError: (err) => {
        const e = err as unknown as ApiError;
        const code = e?.code;
        if (code === 'HTTP_401' || code === 'UNAUTHORIZED' || code === 'OFFLINE') return;
        window.dispatchEvent(new CustomEvent(QUERY_ERR_EVENT, { detail: e }));
      },
    }),
    defaultOptions: { queries: { refetchOnWindowFocus: false, retry: 1 } },
  });
}

export function ApiProvider({ children }: { children: React.ReactNode }) {
  const [qc] = React.useState(() => makeQueryClient());
  return <QueryClientProvider client={qc}>{children}<QueryErrorToast /></QueryClientProvider>;
}

// Pasang sekali di ApiProvider: toast untuk semua query yang gagal.
function QueryErrorToast() {
  const toast = useToast();
  React.useEffect(() => {
    const h = (ev: Event) => {
      const e = (ev as CustomEvent).detail as ApiError;
      toast(e?.message || 'Gagal memuat data', 'danger');
    };
    window.addEventListener(QUERY_ERR_EVENT, h);
    return () => window.removeEventListener(QUERY_ERR_EVENT, h);
  }, [toast]);
  return null;
}

// ---- State utilitas untuk halaman: loading & error konsisten ----
export function QueryLoading({ label = 'Memuat…' }: { label?: string }) {
  return (
    <Card aria-busy="true" style={{ display: 'grid', gap: 8 }}>
      {label && <span style={{ color: 'var(--text-muted)' }}>{label}</span>}
      <SkeletonList rows={3} />
    </Card>
  );
}

// Gate query: loading → skeleton, error → QueryError, sisanya render children.
// Pakai di halaman daftar agar state loading/error konsisten (FR-11.5).
export type QueryState = { isLoading: boolean; error: unknown; refetch?: () => void };
export function QueryGate({ query, skeleton, children }: { query: QueryState; skeleton?: React.ReactNode; children: React.ReactNode }) {
  if (query.isLoading) return <>{skeleton ?? <QueryLoading />}</>;
  if (query.error) return <QueryError error={query.error} onRetry={query.refetch} />;
  return <>{children}</>;
}

export function QueryError({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  const e = error as ApiError | null;
  const msg = e?.message || 'Terjadi kesalahan.';
  const auth = e?.code === 'HTTP_401' || e?.code === 'UNAUTHORIZED';
  return (
    <Card style={{ borderColor: 'var(--danger)' }}>
      <Badge tone="danger">{auth ? 'Sesi berakhir' : 'Gagal memuat'}</Badge>
      <div style={{ marginTop: 8, fontSize: 14 }}>{auth ? 'Silakan login ulang.' : msg}</div>
      {onRetry && !auth && <button className="btn btn-ghost" style={{ marginTop: 10 }} onClick={onRetry}>Coba lagi</button>}
    </Card>
  );
}

export { useQuery, useMutation, useQueryClient };
export const API_BASE = BASE;
