// Uji beban k6 150 VU — FlowCBT (P2):Splash login guru lalu ramping 150 VU
// pola monitoring (GET daftar ujian, detail, laporan, audit log, pencarian)
// + 20 VU siswa card-lookup publik. Threshold: p95 < 1.5s, error < 1%.
//
// Jalankan: k6 run deploy/loadtest/k6-150vu.js   (BASE default http://127.0.0.1:8080)
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Rate } from 'k6/metrics';

// error riil = status >= 500; 429 (rate limit) adalah respons yang diharapkan
const realFail = new Rate('real_fail');

let BASE = __ENV.BASE || 'http://127.0.0.1:8080/api/v1';
if (!BASE.endsWith('/api/v1')) BASE = BASE.replace(/\/$/, '') + '/api/v1';
const TEACHER = __ENV.TEACHER_EMAIL || 'guru@demo.cbt';
const TEACHER_PASS = __ENV.TEACHER_PASS || 'Guru#12345';

export const options = {
  scenarios: {
    guru_150: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '20s', target: 50 },
        { duration: '40s', target: 150 },
        { duration: '20s', target: 150 },
        { duration: '15s', target: 0 },
      ],
      gracefulRampDown: '10s',
      exec: 'guru',
    },
    siswa_lookup: {
      executor: 'constant-vus',
      vus: 5,
      duration: '95s',
      exec: 'siswa',
    },
  },
  thresholds: {
    http_req_duration: ['p(95)<1500'],
    'real_fail': ['rate<0.01'],
  },
};

let token = '';
export function setup() {
  const res = http.post(BASE + '/auth/login', JSON.stringify({ email: TEACHER, password: TEACHER_PASS }), {
    headers: { 'Content-Type': 'application/json' },
  });
  if (res.status !== 200) throw new Error('login setup gagal: ' + res.status + ' ' + res.body);
  return { token: JSON.parse(res.body).access_token };
}

const PATHS = [
  '/exams?limit=20',
  '/exams/0b8889fe-b37d-4c42-8c57-7024f40fbdf0',
  '/exams/0b8889fe-b37d-4c42-8c57-7024f40fbdf0/attempts?limit=20',
  '/question-sets?limit=20',
  '/students?limit=20',
  '/reports/exams?limit=20',
  '/audit-logs?limit=20',
  '/search?q=demo',
  '/auth/me',
];

export function guru(data) {
  const h = { headers: { Authorization: 'Bearer ' + data.token } };
  const p = PATHS[Math.floor(Math.random() * PATHS.length)];
  const res = http.get(BASE + p, h);
  check(res, { ['GET ' + p + ' ok']: r => r.status === 200 });
  realFail.add(res.status >= 500);
  sleep(1);
}

export function siswa() {
  const res = http.post(BASE + '/student/auth/card-lookup', JSON.stringify({ card_number: 'TS26-NWY0-G' }), {
    headers: { 'Content-Type': 'application/json' },
  });
  check(res, { 'card-lookup 2xx/4xx wajar': r => r.status === 200 || r.status === 404 || r.status === 429 });
  realFail.add(res.status >= 500);
  sleep(2);
}
