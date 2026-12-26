-- EF-04: index keyset pagination siswa berdasarkan (name, id) dan filter kelas.
CREATE INDEX IF NOT EXISTS idx_students_tenant_name_id
  ON students (tenant_id, name, id)
  WHERE merged_into_id IS NULL;

CREATE INDEX IF NOT EXISTS idx_students_tenant_class_name_id
  ON students (tenant_id, class_id, name, id)
  WHERE merged_into_id IS NULL;
