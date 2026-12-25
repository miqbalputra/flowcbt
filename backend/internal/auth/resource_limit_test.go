package auth

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

func TestRateLimiterHardCapEvictsLRU(t *testing.T) {
	r := NewRateLimiter()
	for i := 0; i < maxRateBuckets; i++ {
		if !r.Allow("cap:"+strconv.Itoa(i), 1) {
			t.Fatalf("bucket %d harus diterima saat masih di bawah cap", i)
		}
	}
	if !r.Allow("cap:overflow", 1) {
		t.Fatal("bucket baru harus menggantikan entri LRU")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buckets) != maxRateBuckets {
		t.Fatalf("jumlah bucket = %d, hard cap = %d", len(r.buckets), maxRateBuckets)
	}
	if _, exists := r.buckets["cap:0"]; exists {
		t.Fatal("bucket paling lama tidak dieviksi")
	}
	if _, exists := r.buckets["cap:overflow"]; !exists {
		t.Fatal("bucket baru tidak disimpan")
	}
}

func TestArgon2ContextCancellationAndParameterGuard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashPasswordContext(ctx, "secret"); !errors.Is(err, context.Canceled) {
		t.Fatalf("HashPasswordContext error = %v, want context.Canceled", err)
	}
	if VerifyPasswordContext(context.Background(), "secret", "$argon2id$v=19$m=4294967295,t=2,p=2$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA") {
		t.Fatal("parameter memory ekstrem harus ditolak sebelum alokasi")
	}
	if err := ConfigureArgon2Concurrency(0); err == nil {
		t.Fatal("concurrency nol harus ditolak")
	}
}

func TestArgonReconfigureDrainsOldSlots(t *testing.T) {
	if err := ConfigureArgon2Concurrency(1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ConfigureArgon2Concurrency(2) })
	old := globalArgonLimiter.sem
	old <- struct{}{} // simulasikan satu operasi lama yang masih memakai slot
	done := make(chan error, 1)
	go func() { done <- ConfigureArgon2Concurrency(2) }()
	select {
	case err := <-done:
		<-old // bersihkan simulasi bila implementasi keliru kembali terlalu awal
		t.Fatalf("reconfigure tidak menunggu operasi lama: %v", err)
	case <-time.After(20 * time.Millisecond):
		// Expected: writer terblokir menunggu slot lama.
	}
	<-old // operasi lama selesai; reconfigure boleh memasang semaphore baru
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("reconfigure deadlock setelah slot lama dilepaskan")
	}
}
