// Kompatibilitas impor lama area guru. Implementasi terpusat di lib/upload agar
// upload/download selalu memakai header Authorization dan perilaku yang sama.
export { apiUrl, downloadFile, uploadFile } from '@/lib/upload'
