// Correctness gate k6: satu VU/satu iterasi terhadap API seeded yang nyata.
// Berbeda dari load test 150 VU, gate ini sengaja membuktikan satu flow siswa
// berhasil dan selesai, bukan hanya memeriksa sintaks atau status endpoint.
//
// Wajib diisi dari seed/CI disposable (jangan menebak token):
//   EXAM_ID, EXAM_TOKEN, EXAM_CODE, ALLOW_DESTRUCTIVE_CORRECTNESS=true
// Flag destruktif wajib karena gate me-reset attempt milik siswa uji.
// Opsional: BASE, TEACHER_EMAIL, TEACHER_PASS, STUDENT_USERNAME, STUDENT_PASS,
//           STUDENT_QUESTION_ORDER, STUDENT_ANSWER_JSON (JSON, default "A").

import http from 'k6/http';
import { check } from 'k6';
import { Counter } from 'k6/metrics';

let BASE = (__ENV.BASE || 'http://127.0.0.1:8080/api/v1').replace(/\/+$/, '');
if (!BASE.endsWith('/api/v1')) BASE += '/api/v1';
const TEACHER = __ENV.TEACHER_EMAIL || 'guru@demo.cbt';
const TEACHER_PASS = __ENV.TEACHER_PASS || 'Guru#12345';
const STUDENT = __ENV.STUDENT_USERNAME || 'siswa2012';
const STUDENT_PASS = __ENV.STUDENT_PASS || 'Siswa#123';
const EXAM_ID = (__ENV.EXAM_ID || '').trim();
const EXAM_TOKEN = (__ENV.EXAM_TOKEN || '').trim();
const EXAM_CODE = (__ENV.EXAM_CODE || '').trim();
const QUESTION_ORDER = Number(__ENV.STUDENT_QUESTION_ORDER || 1);
const ALLOW_DESTRUCTIVE = __ENV.ALLOW_DESTRUCTIVE_CORRECTNESS === 'true';
const correctnessCompleted = new Counter('correctness_completed');

export const options = {
  vus: 1,
  iterations: 1,
  thresholds: {
    checks: ['rate==1'],
    http_req_failed: ['rate==0'],
    correctness_completed: ['count==1'],
  },
};

function params(token, expected, json = false) {
  const headers = {};
  if (json) headers['Content-Type'] = 'application/json';
  if (token) headers.Authorization = `Bearer ${token}`;
  // Hanya status kontrak yang dikecualikan dari http_req_failed. Untuk flow
  // correctness tidak ada 4xx yang dianggap wajar.
  return { headers, responseCallback: http.expectedStatuses(...expected) };
}

function getJSON(path, token, expected = [200]) {
  return http.get(BASE + path, params(token, expected));
}

function postJSON(path, body, token, expected = [200]) {
  return http.post(BASE + path, JSON.stringify(body), params(token, expected, true));
}

function requireStatus(res, expected, label) {
  const passed = check(res, { [label]: (r) => r.status === expected });
  if (!passed) throw new Error(`${label}: status=${res.status}, expected=${expected}`);
}

function requireBody(res, label, predicate) {
  const passed = check(res, { [label]: predicate });
  if (!passed) throw new Error(`${label}: response contract tidak terpenuhi`);
}

export default function () {
  if (!EXAM_ID || !EXAM_TOKEN || !EXAM_CODE) {
    throw new Error('EXAM_ID, EXAM_TOKEN, dan EXAM_CODE wajib dari seed; token tidak boleh ditebak');
  }
  if (!ALLOW_DESTRUCTIVE) {
    throw new Error('ALLOW_DESTRUCTIVE_CORRECTNESS=true wajib; gate ini me-reset attempt dan hanya boleh berjalan pada seed/disposable environment');
  }
  if (!Number.isInteger(QUESTION_ORDER) || QUESTION_ORDER < 1) {
    throw new Error('STUDENT_QUESTION_ORDER harus berupa integer positif');
  }

  const teacherLogin = postJSON('/auth/login', { email: TEACHER, password: TEACHER_PASS }, null);
  requireStatus(teacherLogin, 200, 'correctness login guru');
  const teacherToken = teacherLogin.json('access_token');
  requireBody(teacherLogin, 'correctness token guru flat', () => Boolean(teacherToken));

  const studentLogin = postJSON('/student/auth/login', {
    username: STUDENT,
    password: STUDENT_PASS,
  }, null);
  requireStatus(studentLogin, 200, 'correctness login siswa');
  const studentToken = studentLogin.json('access_token');
  const student = studentLogin.json('student');
  requireBody(studentLogin, 'correctness identitas siswa flat', () => Boolean(studentToken && student && student.id));

  // Reset hanya attempt milik student yang sedang login. Ini membuat gate
  // repeatable tanpa menghapus/menebak attempt tenant atau siswa lain.
  const attemptsResponse = getJSON(`/exams/${EXAM_ID}/attempts?limit=100`, teacherToken);
  requireStatus(attemptsResponse, 200, 'correctness daftar attempt');
  const attempts = attemptsResponse.json('data') || [];
  requireBody(attemptsResponse, 'correctness envelope data attempt', () => Array.isArray(attempts));
  for (const previous of attempts.filter((row) => row.student_id === student.id)) {
    if (['in_progress', 'pending_sync'].includes(previous.status)) {
      const forced = postJSON(`/exams/${EXAM_ID}/participants/${student.id}/force-submit`, {}, teacherToken);
      requireStatus(forced, 200, 'correctness force-submit attempt lama');
    }
    const reset = postJSON(`/exams/${EXAM_ID}/participants/${student.id}/reset-attempt`, {}, teacherToken);
    requireStatus(reset, 200, 'correctness reset attempt lama');
  }

  const myExamsResponse = getJSON('/student/me/exams', studentToken);
  requireStatus(myExamsResponse, 200, 'correctness ujian siswa');
  const grouped = myExamsResponse.json('data') || {};
  const openExam = (grouped.open || []).find((item) => item.id === EXAM_ID && item.exam_code === EXAM_CODE);
  requireBody(myExamsResponse, 'correctness ujian target open', () => Boolean(openExam));

  // Router memiliki alias /attempts dan /student/attempts. Gate ini sengaja
  // memakai alias /student/attempts; smoke Python memakai alias top-level.
  // Kontrak start saat ini FLAT (bukan {data: ...}), sesuai handlers_student.go.
  const start = postJSON(`/student/exams/${EXAM_ID}/start`, { token: EXAM_TOKEN }, studentToken, [201]);
  requireStatus(start, 201, 'correctness start');
  const started = start.json();
  const attemptID = started.attempt_id;
  const questions = (started.package || {}).questions || [];
  const question = questions.find((item) => item.order_no === QUESTION_ORDER);
  requireBody(start, 'correctness start flat attempt dan paket', () => Boolean(attemptID && question));

  let answer;
  try {
    answer = JSON.parse(__ENV.STUDENT_ANSWER_JSON || '"A"');
  } catch (err) {
    throw new Error(`STUDENT_ANSWER_JSON bukan JSON valid: ${err}`);
  }
  const eventID = `k6-correctness-${Date.now()}-${Math.floor(Math.random() * 1000000)}`;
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
  requireStatus(sync, 200, 'correctness sync');
  const syncData = sync.json('data') || {};
  requireBody(sync, 'correctness envelope data sync dan ACK', () =>
    (syncData.acked || []).includes(eventID) && (syncData.rejected || []).length === 0);

  const submit = postJSON(`/student/attempts/${attemptID}/submit`, {
    client_event_id: `${eventID}-submit`,
    client_elapsed_ms: 1500,
  }, studentToken);
  requireStatus(submit, 200, 'correctness submit');
  const submitData = submit.json('data') || {};
  requireBody(submit, 'correctness envelope data submit final', () =>
    submitData.attempt_id === attemptID && ['submitted', 'graded'].includes(submitData.status));

  const result = getJSON(`/student/attempts/${attemptID}/result`, studentToken);
  requireStatus(result, 200, 'correctness result');
  const resultData = result.json('data') || {};
  const answerResult = (resultData.per_question || []).find((item) => item.question_id === question.id);
  requireBody(result, 'correctness jawaban benar dan skor positif', () =>
    answerResult && answerResult.is_correct === true && answerResult.score > 0 && resultData.score > 0);

  // Metric ini membuat threshold gagal bila flow berhenti sebelum result yang
  // terbukti benar, meskipun runner salah mengonfigurasi nol iterasi.
  correctnessCompleted.add(1);
}
