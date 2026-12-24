package config

import (
	"bytes"
	"testing"
)

func TestJWTSecretPrefersDedicatedEnv(t *testing.T) {
	t.Setenv("JWT_SECRET", "dedicated")
	t.Setenv("DATABASE_URL", "postgres://example")
	key, err := JWTSecret()
	if err != nil || string(key) != "dedicated" {
		t.Fatalf("key=%q err=%v", key, err)
	}
}

func TestJWTSecretDerivedFromDatabaseURL(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	t.Setenv("DATABASE_URL", "postgres://user:pass@host/db")
	a, err := JWTSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := JWTSecret()
	if !bytes.Equal(a, b) {
		t.Fatal("derived key is not deterministic")
	}
	if bytes.Contains(a, []byte("pass")) || string(a) == "defaultsecret" {
		t.Fatal("derived key leaks or equals known fallback")
	}
	t.Setenv("DATABASE_URL", "postgres://user:other@host/db")
	c, _ := JWTSecret()
	if bytes.Equal(a, c) {
		t.Fatal("derived key does not depend on DATABASE_URL")
	}
}

func TestJWTSecretFailsClosedWithoutAnySecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	t.Setenv("DATABASE_URL", "")
	if _, err := JWTSecret(); err == nil {
		t.Fatal("expected error without JWT_SECRET and DATABASE_URL")
	}
}
