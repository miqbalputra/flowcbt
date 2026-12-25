// Deep-link lama tetap berfungsi, tetapi selalu menuju form tamu anonim baru;
// tidak ada lookup kartu atau prefill identitas akun.
import { Navigate } from 'react-router-dom'

export default function Guest() {
  return <Navigate to="/s/login?jalur=tamu" replace />
}
