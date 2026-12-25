// Uji beban k6 — FlowCBT smoke load test (audit P2 #5).
// Jalankan dari VPS (target internal):
//   k6 run deploy/loadtest/k6-smoke.js
//   # atau eksplisit: k6 run -e BASE=http://127.0.0.1:8080 deploy/loadtest/k6-smoke.js
//   # BASE tanpa /api/v1 otomatis dilengkapi.
//
// Guru/monitor memakai satu login setup; siswa menguji kontrak card-lookup
// yang sekarang sengaja dinonaktifkan (410) dengan kemungkinan 429 rate-limit.
// Hanya status yang didaftarkan sebagai expected yang dikecualikan dari
// http_req_failed. Threshold checks dan HTTP failure bersifat strict.

import http from 'k6/http';
import { check, sleep } from 'k6';

let BASE = __ENV.BASE || 'http://127.0.0.1:8080/api/v1';
if (!BASE.endsWith('/api/v1')) BASE = BASE.replace(/\/$/, '') + '/api/v1';
const TEACHER = __ENV.TEACHER_EMAIL || 'guru@demo.cbt';
const TEACHER_PASS = __ENV.TEACHER_PASS || 'Guru#12345';

export const options = {
  scenarios: {
    guru_monitor: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '10s', target: 10 },
        { duration: '30s', target: 30 },
        { duration: '10s', target: 0 },
      ],
      exec: 'guru',
    },
    siswa_masuk: {
      executor: 'constant-vus',
      vus: 1,
      duration: '50s',
      exec: 'siswa',
    },
  },
  thresholds: {
    checks: ['rate==1'],
    http_req_failed: ['rate==0'],
    'http_req_duration{scenario:guru_monitor}': ['p(95)<1500'],
    'http_req_duration{scenario:siswa_masuk}': ['p(95)<1500'],
  },
};

// Login sekali saja: access token berlaku 15 menit; login sendiri di-rate-limit
// per-IP dan per-akun, jadi menghujani /auth/login bukan model beban nyata.
export function setup() {
  const res = http.post(`${BASE}/auth/login`, JSON.stringify({
    email: TEACHER,
    password: TEACHER_PASS,
  }), {
    headers: { 'Content-Type': 'application/json' },
    responseCallback: http.expectedStatuses(200),
  });
  check(res, { 'setup login 200': (r) => r.status === 200 });
  const tok = res.json('access_token');
  if (res.status !== 200 || !tok) {
    throw new Error(`setup: login guru gagal status=${res.status}; periksa TEACHER_EMAIL/TEACHER_PASS`);
  }
  const exams = http.get(`${BASE}/exams?limit=20`, teacherParams(tok));
  check(exams, { 'setup daftar ujian 200': (r) => r.status === 200 });
  const items = exams.json('data') || [];
  const exam = __ENV.EXAM_ID ? items.find((item) => item.id === __ENV.EXAM_ID) : items[0];
  if (exams.status !== 200 || !exam) throw new Error('setup: tidak ada ujian seed untuk load test');
  return {
    token: tok,
    examCode: __ENV.EXAM_CODE || exam.exam_code,
    examToken: __ENV.EXAM_TOKEN || exam.token,
  };
}

function teacherParams(token) {
  return {
    headers: { Authorization: `Bearer ${token}` },
    responseCallback: http.expectedStatuses(200),
  };
}

export function guru(data) {
  const exams = http.get(`${BASE}/exams`, teacherParams(data.token));
  check(exams, { 'daftar ujian 200': (r) => r.status === 200 });

  const live = http.get(`${BASE}/reports/live`, teacherParams(data.token));
  check(live, { 'dashboard live 200': (r) => r.status === 200 });

  const history = http.get(`${BASE}/reports/history`, teacherParams(data.token));
  check(history, { 'riwayat 200': (r) => r.status === 200 });
  sleep(1);
}

// Request valid ke endpoint compat yang dinonaktifkan: 410 adalah kontrak,
// 429 adalah rate-limit yang memang diharapkan pada burst. 400/401/404/5xx
// tidak dimasukkan sebagai expected dan akan menggagalkan threshold.
export function siswa(data) {
  const res = http.post(`${BASE}/student/auth/card-lookup`, JSON.stringify({
    exam_code: data.examCode,
    token: data.examToken,
    card_number: __ENV.CARD_NUMBER || 'TS26-NWY0-G',
  }), {
    headers: { 'Content-Type': 'application/json' },
    responseCallback: http.expectedStatuses(410, 429),
  });
  check(res, {
    'card-lookup hanya 410/429 expected': (r) => [410, 429].includes(r.status),
    'card-lookup 410 memakai kode kontrak': (r) => r.status !== 410 || r.json('code') === 'CARD_LOOKUP_DISABLED',
  });
  sleep(2);
}
