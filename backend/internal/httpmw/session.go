package httpmw

import (
	"errors"
	"time"

	"flowcbt/backend/internal/auth"

	"github.com/golang-jwt/jwt/v5"
)

// SignSessionAccessToken menerbitkan access token penuh dengan jti yang sama
// dengan refresh_tokens.id. Issuer memanggil helper ini SETELAH INSERT ...
// RETURNING id tetapi di dalam transaksi yang sama; kegagalan signing akan
// rollback row sehingga tidak ada sesi DB tanpa access token yang sah.
//
// auth.SignAccessToken sengaja tidak diubah untuk kompatibilitas issuer legacy
// dan token pre2fa. Token penuh tanpa jti diperlakukan sebagai legacy oleh
// CurrentStatusChecker dan harus ditukar melalui refresh.
func SignSessionAccessToken(secret string, claims *auth.Claims, ttl time.Duration, sessionID string) (string, error) {
	if claims == nil || sessionID == "" {
		return "", errors.New("claims dan session ID wajib ada")
	}
	now := time.Now()
	claims.RegisteredClaims = jwt.RegisteredClaims{
		ID:        sessionID,
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		IssuedAt:  jwt.NewNumericDate(now),
		Issuer:    "flowcbt",
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}
