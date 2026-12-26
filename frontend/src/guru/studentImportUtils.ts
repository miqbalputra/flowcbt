// Utilitas pratinjau impor siswa (murni, teruji): pesan masalah per baris,
// ringkasan, dan berkas koreksi CSV yang bisa diperbaiki lalu diunggah ulang.
export type ImportPreviewRow = Record<string, any>

export function importRowProblem(row: ImportPreviewRow): string {
  if (Array.isArray(row.errors) && row.errors.length) {
    return row.errors.map((e: any) => (typeof e === 'string' ? e : String(e?.message ?? ''))).filter(Boolean).join('; ')
  }
  if (row.valid === false || row.ok === false) {
    return String(row.message ?? row.error_message ?? 'Baris tidak valid')
  }
  if (row.valid === true || row.ok === true) return ''
  if (!String(row.full_name ?? row.name ?? '').trim()) return 'Nama kosong'
  const g = String(row.gender ?? '').trim().toUpperCase()
  if (g !== 'L' && g !== 'P') return 'Jenis kelamin harus L atau P'
  if (!String(row.class_name ?? row.class_id ?? '').trim()) return 'Kelas belum terisi'
  if (Array.isArray(row.warnings) && row.warnings.length) {
    return row.warnings.map((w: any) => String(typeof w === 'string' ? w : w?.message ?? '')).filter(Boolean).join('; ')
  }
  return ''
}

export function importPreviewStats(rows: ImportPreviewRow[]) {
  let valid = 0
  let problems = 0
  let duplicates = 0
  for (const row of rows) {
    const problem = importRowProblem(row)
    if (problem) {
      problems++
      if (/duplik|duplicate|sudah ada/i.test(problem)) duplicates++
    } else {
      valid++
    }
  }
  return { total: rows.length, valid, problems, duplicates }
}

export function csvCell(value: unknown): string {
  const text = String(value ?? '')
  return /[",\r\n]/.test(text) ? `"${text.replace(/"/g, '""')}"` : text
}

/** CSV koreksi berisi baris bermasalah dengan kolom template + Catatan.
 *  BOM ditambahkan agar Excel membaca UTF-8 dengan benar. */
export function buildImportCorrectionCsv(rows: ImportPreviewRow[]): string {
  const header = ['Nama', 'Jenis Kelamin', 'Kelas', 'NIS', 'Catatan']
  const lines = [header.join(',')]
  for (const row of rows) {
    const problem = importRowProblem(row)
    if (!problem) continue
    lines.push([
      csvCell(row.name ?? row.full_name ?? ''),
      csvCell(row.gender ?? ''),
      csvCell(row.class_name ?? row.class ?? ''),
      csvCell(row.nis ?? ''),
      csvCell(problem),
    ].join(','))
  }
  return `\uFEFF${lines.join('\r\n')}\r\n`
}
