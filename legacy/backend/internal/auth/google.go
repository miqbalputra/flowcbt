package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GoogleTokeninfoVerifier memverifikasi id_token via endpoint tokeninfo Google.
type GoogleTokeninfoVerifier struct {
	ClientID string
	HTTP     *http.Client
}

func (g GoogleTokeninfoVerifier) Verify(ctx context.Context, idToken string) (string, string, error) {
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	url := "https://oauth2.googleapis.com/tokeninfo?id_token=" + url.QueryEscape(idToken)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("tokeninfo status %d", resp.StatusCode)
	}
	var payload struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		Aud           string `json:"aud"`
		Iss           string `json:"iss"`
		Exp           int64  `json:"exp"`
		EmailVerified string `json:"email_verified"` // tokeninfo mengembalikan string "true"/"false"
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", "", err
	}
	// Verifikasi lokal tambahan selain tokeninfo: aud wajib cocok, iss & exp dicek.
	if g.ClientID == "" || !strings.EqualFold(payload.Aud, g.ClientID) {
		return "", "", fmt.Errorf("aud tidak cocok")
	}
	if payload.Iss != "accounts.google.com" && payload.Iss != "https://accounts.google.com" {
		return "", "", fmt.Errorf("iss tidak dikenal")
	}
	if payload.Exp == 0 || time.Now().Unix() > payload.Exp {
		return "", "", fmt.Errorf("token kedaluwarsa")
	}
	// B-09: jangan percaya akun Google dengan email belum terverifikasi.
	if !strings.EqualFold(payload.EmailVerified, "true") {
		return "", "", fmt.Errorf("email Google belum terverifikasi")
	}
	return payload.Sub, payload.Email, nil
}
