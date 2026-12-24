package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"os"
)

// JWTSecret returns the HS256 signing key.
//
// A dedicated JWT_SECRET is preferred. Production historically ran
// without one and fell back to a hardcoded, publicly known secret,
// which let anyone forge a token for any user. Rather than breaking
// auth on deploy (fail closed with no key at all) or keeping the
// known fallback, the key is derived with domain separation from
// DATABASE_URL, an existing high-entropy server secret: forging a
// token then requires already knowing the database credentials.
// Setting a dedicated JWT_SECRET later simply rotates access tokens
// (15 minute lifetime; refresh tokens keep working).
func JWTSecret() ([]byte, error) {
	if secret := os.Getenv("JWT_SECRET"); secret != "" {
		return []byte(secret), nil
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return nil, errors.New("JWT_SECRET is not configured")
	}
	mac := hmac.New(sha256.New, []byte(databaseURL))
	mac.Write([]byte("moneytracker/jwt-signing-key/v1"))
	return mac.Sum(nil), nil
}
