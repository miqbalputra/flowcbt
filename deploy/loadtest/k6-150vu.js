// Uji beban k6: ramp hingga 150 VU guru + 5 VU kontrak siswa.
// Setup wajib menyelesaikan satu flow siswa yang benar (login → start → sync →
// submit → result dengan jawaban benar) sebelum scenario beban dijalankan.
// Setup me-reset attempt siswa uji, sehingga WAJIB set
// ALLOW_DESTRUCTIVE_CORRECTNESS=true hanya pada seed/disposable environment.
// Jalankan: k6 run deploy/loadtest/k6-150vu.js
// Kredensial/token seed dapat dioverride melalui environment, tidak di-hardcode.

import http from 'k6/http';
import { check, sleep } from 'k6';

let BASE = __ENV.BASE || 'http://127.0.0.1:8080/api/v1';
if (!BASE.endsWith('/api/v1')) BASE = BASE.replace(/\/$/, '') + '/api/v1';
const TEACHER = __ENV.TEACHER_EMAIL || 'guru@demo.cbt';
const TEACHER_PASS = __ENV.TEACHER_PASS || 'Guru#12345';
const STUDENT = __ENV.STUDENT_USERNAME || 'siswa2012';
const STUDENT_PASS = __ENV.STUDENT_PASS || 'Siswa#123';
const QUESTION_ORDER = Number(__ENV.STUDENT_QUESTION_ORDER || 1);
const ALLOW_DESTRUCTIVE = __ENV.ALLOW_DESTRUCTIVE_CORRECTNESS === 'true';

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
    checks: ['rate==1'],
    http_req_failed: ['rate==0'],
    http_req_duration: ['p(95)<1500'],
  },
};

function requestParams(token, expected, json = false) {
  const headers = {};
  if (json) headers['Content-Type'] = 'application/json';
  if (token) headers.Authorization = `Bearer ${token}`;
  return { headers, responseCallback: http.expectedStatuses(...expected) };
}

function getJSON(path, token, expected = [200]) {
  return http.get(BASE + path, requestParams(token, expected));
}

function postJSON(path, body, token, expected = [200]) {
  return http.post(BASE + path, JSON.stringify(body), requestParams(token, expected, true));
}

function expectStatus(res, expected, label) {
  const passed = check(res, { [label]: (r) => r.status === expected });
  if (!passed) throw new Error(`${label}: status=${res.status}, expected=${expected}`);
}

function teacherParams(token) {
  return requestParams(token, [200]);
}

export function setup() {
  if (!ALLOW_DESTRUCTIVE) {
    throw new Error('ALLOW_DESTRUCTIVE_CORRECTNESS=true wajib; setup k6-150vu me-reset attempt dan hanya boleh berjalan pada seed/disposable environment');
  }
  const teacherLogin = postJSON('/auth/login', { email: TEACHER, password: TEACHER_PASS }, null);
  expectStatus(teacherLogin, 200, 'setup login guru');
  const teacherToken = teacherLogin.json('access_token');
  if (!teacherToken) throw new Error('setup: access token guru kosong');

  const examsResponse = getJSON('/exams?limit=20', teacherToken);
  expectStatus(examsResponse, 200, 'setup daftar ujian');
  const exams = examsResponse.json('data') || [];
  const exam = __ENV.EXAM_ID ? exams.find((item) => item.id === __ENV.EXAM_ID) : exams[0];
  if (!exam) throw new Error('setup: ujian seed yang diminta tidak ditemukan');
  const examID = exam.id;
  const examCode = __ENV.EXAM_CODE || exam.exam_code;
  const examToken = __ENV.EXAM_TOKEN || exam.token;
  if (!examToken) throw new Error('setup: token ujian seed kosong; set EXAM_TOKEN');

  const studentLogin = postJSON('/student/auth/login', {
    username: STUDENT,
    password: STUDENT_PASS,
  }, null);
  expectStatus(studentLogin, 200, 'setup login siswa');
  const studentToken = studentLogin.json('access_token');
  const student = studentLogin.json('student');
  if (!studentToken || !student || !student.id) throw new Error('setup: sesi/identitas siswa tidak lengkap');

  // Buat satu slot attempt bila run sebelumnya meninggalkan attempt milik siswa.
  const attemptsResponse = getJSON(`/exams/${examID}/attempts?limit=20`, teacherToken);
  expectStatus(attemptsResponse, 200, 'setup daftar attempt');
  const attempts = attemptsResponse.json('data') || [];
  const previous = attempts.find((row) => row.student_id === student.id);
  if (previous) {
    if (['in_progress', 'pending_sync'].includes(previous.status)) {
      const forced = postJSON(`/exams/${examID}/participants/${student.id}/force-submit`, {}, teacherToken);
      expectStatus(forced, 200, 'setup force-submit attempt lama');
    }
    const reset = postJSON(`/exams/${examID}/participants/${student.id}/reset-attempt`, {}, teacherToken);
    expectStatus(reset, 200, 'setup reset attempt lama');
  }

  const myExamsResponse = getJSON('/student/me/exams', studentToken);
  expectStatus(myExamsResponse, 200, 'setup ujian siswa');
  const grouped = myExamsResponse.json('data') || {};
  const openExam = (grouped.open || []).find((item) => item.id === examID);
  if (!openExam) throw new Error('setup correctness: ujian target tidak open setelah reset');

  const start = postJSON(`/student/exams/${examID}/start`, { token: examToken }, studentToken, [201]);
  expectStatus(start, 201, 'setup correctness start');
  const started = start.json();
  const attemptID = started.attempt_id;
  const questions = (started.package || {}).questions || [];
  const question = questions.find((item) => item.order_no === QUESTION_ORDER);
  if (!attemptID || !question) throw new Error('setup correctness: attempt/paket soal tidak lengkap');

  let answer;
  try {
    answer = JSON.parse(__ENV.STUDENT_ANSWER_JSON || '"A"');
  } catch (err) {
    throw new Error(`setup correctness: STUDENT_ANSWER_JSON bukan JSON valid: ${err}`);
  }
  const eventID = `k6-${Date.now()}-${Math.floor(Math.random() * 1000000)}`;
  const sync = postJSON(`/student/attempts/${attemptID}/answers:sync`, {
    events: [{
      client_event_id: eventID,
      type: 'answer',
      question_id: question.id,
      payload: { question_id: question.id, answer },
      client_ts: Date.now(),
      seq: 1,
    }],
    client_elapsed_ms: 1000,
  }, studentToken);
  expectStatus(sync, 200, 'setup correctness sync');
  const syncPassed = check(sync, {
    'setup correctness jawaban di-ACK': (r) => {
      const data = r.json('data') || {};
      return (data.acked || []).includes(eventID) && (data.rejected || []).length === 0;
    },
  });
  if (!syncPassed) throw new Error('setup correctness: jawaban tidak di-ACK');

  const submit = postJSON(`/student/attempts/${attemptID}/submit`, {
    client_event_id: `${eventID}-submit`,
    client_elapsed_ms: 1500,
  }, studentToken);
  expectStatus(submit, 200, 'setup correctness submit');
  const submitPassed = check(submit, {
    'setup correctness attempt final': (r) => {
      const data = r.json('data') || {};
      return data.attempt_id === attemptID && ['submitted', 'graded'].includes(data.status);
    },
  });
  if (!submitPassed) throw new Error('setup correctness: submit tidak memfinalisasi attempt');

  const result = getJSON(`/student/attempts/${attemptID}/result`, studentToken);
  expectStatus(result, 200, 'setup correctness result');
  const resultPassed = check(result, {
    'setup correctness jawaban benar dan skor positif': (r) => {
      const data = r.json('data') || {};
      const answerResult = (data.per_question || []).find((item) => item.question_id === question.id);
      return answerResult && answerResult.is_correct === true && answerResult.score > 0 && data.score > 0;
    },
  });
  if (!resultPassed) {
    throw new Error('setup correctness: jawaban tidak terbukti benar; set STUDENT_QUESTION_ORDER/STUDENT_ANSWER_JSON sesuai seed');
  }

  return { token: teacherToken, examID, examCode, examToken };
}

function monitoringPaths(examID) {
  return [
    '/exams?limit=20',
    `/exams/${examID}`,
    `/exams/${examID}/attempts?limit=20`,
    '/question-sets?limit=20',
    '/students?limit=20',
    '/reports/live',
    '/reports/live/' + examID,
    '/reports/history',
    '/reports/exams/' + examID,
    '/auth/me',
  ];
}

export function guru(data) {
  const paths = monitoringPaths(data.examID);
  const path = paths[Math.floor(Math.random() * paths.length)];
  // Hanya 200 expected untuk monitoring. 401/404/429/5xx adalah kegagalan
  // kontrak/SLO dan dihitung oleh http_req_failed serta checks.
  const res = http.get(BASE + path, teacherParams(data.token));
  check(res, { ['GET ' + path + ' ok']: (r) => r.status === 200 });
  sleep(1);
}

// Endpoint compat sengaja dinonaktifkan: 410 dan rate-limit 429 adalah satu-satunya
// 4xx expected untuk request valid. 400/401/404 tidak disembunyikan sebagai "wajar".
export function siswa(data) {
  const res = postJSON('/student/auth/card-lookup', {
    exam_code: data.examCode,
    token: data.examToken,
    card_number: __ENV.CARD_NUMBER || 'TS26-NWY0-G',
  }, null, [410, 429]);
  check(res, {
    'card-lookup hanya 410/429 expected': (r) => [410, 429].includes(r.status),
    'card-lookup 410 memakai kode kontrak': (r) => r.status !== 410 || r.json('code') === 'CARD_LOOKUP_DISABLED',
  });
  sleep(2);
}
