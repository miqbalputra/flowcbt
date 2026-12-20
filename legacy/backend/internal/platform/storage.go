package platform

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Storage adalah antarmuka object storage (S3/MinIO di produksi; local dir untuk dev/sandbox).
type Storage interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, mime string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	URL(key string) string
}

type LocalStorage struct{ Dir string }

func NewLocalStorage(dir string) (*LocalStorage, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &LocalStorage{Dir: dir}, nil
}

// safePath memastikan key hasil Join tidak pernah keluar dari root storage
// (perlindungan path-traversal berlapis; key memang sudah diacak server-side).
func (s *LocalStorage) safePath(key string) (string, error) {
	root := filepath.Clean(s.Dir)
	p := filepath.Join(root, filepath.FromSlash(key))
	if p != root && !strings.HasPrefix(p, root+string(os.PathSeparator)) {
		return "", fmt.Errorf("storage: key tidak valid")
	}
	return p, nil
}

func (s *LocalStorage) Put(ctx context.Context, key string, r io.Reader, size int64, mime string) error {
	p, err := s.safePath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, r)
	return err
}

func (s *LocalStorage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	p, err := s.safePath(key)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

func (s *LocalStorage) Delete(ctx context.Context, key string) error {
	p, err := s.safePath(key)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s *LocalStorage) URL(key string) string { return "/media/" + key }

func NewStorage(cfg Config) (Storage, error) {
	if cfg.StorageKind == "s3" {
		return NewS3Storage(cfg)
	}
	return NewLocalStorage(cfg.StorageDir)
}

// TenantKey membuat object key yang unik per tenant.
func TenantKey(tenantID, prefix, name string) string {
	return fmt.Sprintf("%s/%s/%s-%s", tenantID, prefix, NewIDString(), name)
}

// mediaAllowlist: MIME yang diizinkan untuk media soal (gambar/audio) + ekstensi.
// SVG/HTML/teks DITOLAK — mencegah stored XSS saat media disajikan dari origin publik.
var mediaAllowlist = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
	"audio/mpeg": ".mp3",
	"audio/wav":  ".wav",
	"audio/wave": ".wav",
	"audio/x-wav": ".wav",
	"audio/ogg":  ".ogg",
	"application/ogg": ".ogg",
	"audio/mp4":  ".m4a",
}

// SniffMediaType memvalidasi konten aktual (http.DetectContentType, bukan
// Content-Type yang dideklarasikan klien). Bila hasil sniff tidak dikenali
// (application/octet-stream) dan tipe yang dideklarasikan ada di allowlist,
// tipe deklarasi dipakai. Mengembalikan (mime, ext, ok).
func SniffMediaType(data []byte, declared string) (mime, ext string, ok bool) {
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	ct := http.DetectContentType(head)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	if e, found := mediaAllowlist[ct]; found {
		return ct, e, true
	}
	decl := strings.ToLower(strings.TrimSpace(declared))
	if i := strings.IndexByte(decl, ';'); i >= 0 {
		decl = strings.TrimSpace(decl[:i])
	}
	// Sniff tidak mengenali beberapa biner (mis. MP3 tanpa frame sync di awal):
	// terima tipe deklarasi selama hasil sniff benar-benar octet-stream (bukan
	// teks/HTML/SVG yang bisa dieksekusi browser).
	if ct == "application/octet-stream" {
		if e, found := mediaAllowlist[decl]; found {
			return decl, e, true
		}
	}
	return ct, "", false
}

// SafeObjectKey membangun object key dengan nama acak murni (tanpa nama file
// asli dari klien) + ekstensi hasil sniffing — menghilangkan path traversal dan
// nama file yang bisa menipu penyimpanan/penyajian.
func SafeObjectKey(tenantID, prefix, ext string) string {
	return fmt.Sprintf("%s/%s/%s%s", tenantID, prefix, NewIDString(), ext)
}
