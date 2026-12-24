package config

import (
	"errors"
	"strings"
	"testing"
)

func TestEnsureAvatarColumnRunsIdempotentDDL(t *testing.T) {
	var got string
	calls := 0
	err := ensureAvatarColumn(func(query string) error {
		got = query
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("exec dipanggil %d kali, mau 1", calls)
	}
	// Idempoten dan aman untuk baris lama: IF NOT EXISTS + NOT NULL
	// DEFAULT '' persis seperti tag GORM di models.User.AvatarURL.
	for _, want := range []string{
		"ALTER TABLE users ADD COLUMN IF NOT EXISTS avatar_url",
		"text NOT NULL DEFAULT ''",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("DDL %q tidak mengandung %q", got, want)
		}
	}
}

func TestEnsureAvatarColumnPropagatesError(t *testing.T) {
	boom := errors.New("permission denied")
	err := ensureAvatarColumn(func(string) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err=%v, mau membungkus %v", err, boom)
	}
}

func TestEnsureGoogleLoginCodesTableRunsIdempotentDDL(t *testing.T) {
	var got string
	calls := 0
	err := ensureGoogleLoginCodesTable(func(query string) error {
		got = query
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("exec dipanggil %d kali, mau 1", calls)
	}
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS google_login_codes",
		"code_hash varchar(64) NOT NULL UNIQUE",
		"user_id bigint NOT NULL",
		"expires_at timestamptz NOT NULL",
		"created_at timestamptz NOT NULL",
		"REFERENCES users(id) ON DELETE CASCADE",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("DDL %q tidak mengandung %q", got, want)
		}
	}
}

func TestEnsureGoogleLoginCodesTablePropagatesError(t *testing.T) {
	boom := errors.New("permission denied")
	err := ensureGoogleLoginCodesTable(func(string) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err=%v, mau membungkus %v", err, boom)
	}
}

func TestShouldRunMigrationMatrix(t *testing.T) {
	cases := []struct {
		runMigration, vercel string
		want                 bool
	}{
		{"", "", true},       // lokal: migrasi jalan
		{"", "1", false},     // Vercel: dilewati (EnsureAvatarColumn tetap jalan)
		{"true", "1", true},  // dipaksa
		{"false", "", false}, // dimatikan eksplisit
	}
	for _, tc := range cases {
		t.Setenv("RUN_MIGRATION", tc.runMigration)
		t.Setenv("VERCEL", tc.vercel)
		if got := ShouldRunMigration(); got != tc.want {
			t.Errorf("RUN_MIGRATION=%q VERCEL=%q: got %v, mau %v",
				tc.runMigration, tc.vercel, got, tc.want)
		}
	}
}
