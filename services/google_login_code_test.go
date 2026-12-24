package services

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"money-tracker-ai/models"

	"github.com/golang-jwt/jwt/v5"
	"gorm.io/gorm"
)

// memGoogleLoginCodeRepo meniru semantik repository Postgres:
// Consume menghapus baris hanya bila hash cocok dan belum
// kedaluwarsa, dalam satu langkah terkunci (atomik), sehingga
// replay/race gagal. Yang disimpan hanya hash kode.
type memGoogleLoginCodeRepo struct {
	mu   sync.Mutex
	rows map[string]*models.GoogleLoginCode
}

func newMemGoogleLoginCodeRepo() *memGoogleLoginCodeRepo {
	return &memGoogleLoginCodeRepo{rows: make(map[string]*models.GoogleLoginCode)}
}

func (f *memGoogleLoginCodeRepo) Create(code *models.GoogleLoginCode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *code
	f.rows[code.CodeHash] = &cp
	return nil
}

func (f *memGoogleLoginCodeRepo) Consume(codeHash string, now time.Time) (uint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[codeHash]
	if !ok || !row.ExpiresAt.After(now) {
		return 0, gorm.ErrRecordNotFound
	}
	delete(f.rows, codeHash)
	return row.UserID, nil
}

func (f *memGoogleLoginCodeRepo) DeleteExpired(now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for hash, row := range f.rows {
		if !row.ExpiresAt.After(now) {
			delete(f.rows, hash)
		}
	}
	return nil
}

func newGoogleCodeSvc(oauth OAuthService) (*authService, *fullFakeUserRepo, *memGoogleLoginCodeRepo, *fakeRefreshRepo) {
	users := newFullFakeUserRepo()
	codeRepo := newMemGoogleLoginCodeRepo()
	refreshRepo := newFakeRefreshRepo()
	svc := &authService{
		userRepo:       users,
		googleCodeRepo: codeRepo,
		refreshRepo:    refreshRepo,
		oauthSvc:       oauth,
	}
	return svc, users, codeRepo, refreshRepo
}

func jwtUserID(t *testing.T, access string) uint {
	t.Helper()
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(access, claims); err != nil {
		t.Fatalf("access token tidak bisa dibaca: %v", err)
	}
	uid, ok := claims["user_id"].(float64)
	if !ok {
		t.Fatalf("klaim user_id hilang: %v", claims)
	}
	return uint(uid)
}

// Kode login Google: 64 hex acak, tersimpan sebagai hash (bukan
// plaintext), TTL 90 detik, sekali pakai — replay ditolak dengan
// error generik yang sama seperti kode salah.
func TestGoogleLoginCodeSingleUseAndHashed(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	oauth := &fakeOAuthSvc{info: &GoogleUserInfo{
		ID: "gid-a", Email: "a@example.com", EmailVerified: true, Name: "A",
	}}
	svc, users, codeRepo, refreshRepo := newGoogleCodeSvc(oauth)

	// Baris kedaluwarsa lama harus dibersihkan oportunistik saat
	// kode baru dibuat.
	codeRepo.rows["hash-lama"] = &models.GoogleLoginCode{
		CodeHash: "hash-lama", UserID: 999, ExpiresAt: time.Now().Add(-time.Minute),
	}

	before := time.Now()
	code, err := svc.GoogleLogin("oauth-code")
	if err != nil {
		t.Fatalf("GoogleLogin gagal: %v", err)
	}
	if len(code) != 64 || !validGoogleLoginCode(code) {
		t.Fatalf("kode bukan 64 hex huruf kecil: %q", code)
	}
	if _, ok := codeRepo.rows["hash-lama"]; ok {
		t.Fatal("kode kedaluwarsa tidak dibersihkan saat pembuatan")
	}
	stored, ok := codeRepo.rows[hashToken(code)]
	if !ok {
		t.Fatal("hash kode tidak tersimpan")
	}
	if stored.CodeHash == code || strings.Contains(stored.CodeHash, code) {
		t.Fatal("kode tersimpan plaintext")
	}
	if stored.ExpiresAt.Before(before.Add(80*time.Second)) || stored.ExpiresAt.After(before.Add(googleLoginCodeTTL+5*time.Second)) {
		t.Fatalf("TTL kode bukan ~90 detik: %v", stored.ExpiresAt.Sub(before))
	}
	userA, err := users.FindByEmail("a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if stored.UserID != userA.ID {
		t.Fatalf("kode terikat user %d, mau %d", stored.UserID, userA.ID)
	}

	// Kode salah format / tidak dikenal: error generik yang sama.
	for _, bad := range []string{"", "bukan-hex", strings.Repeat("0", 64), strings.ToUpper(code)} {
		if _, _, err := svc.ExchangeGoogleLoginCode(bad); !errors.Is(err, ErrInvalidGoogleLoginCode) {
			t.Fatalf("kode %q: err=%v, mau ErrInvalidGoogleLoginCode", bad, err)
		}
	}

	access, refresh, err := svc.ExchangeGoogleLoginCode(code)
	if err != nil || access == "" || refresh == "" {
		t.Fatalf("exchange gagal: err=%v", err)
	}
	if got := jwtUserID(t, access); got != userA.ID {
		t.Fatalf("sesi untuk user %d, mau %d", got, userA.ID)
	}
	if rt, ok := refreshRepo.rows[hashToken(refresh)]; !ok || rt.UserID != userA.ID {
		t.Fatal("refresh token tidak tersimpan untuk user A")
	}

	// Replay kode yang sama harus gagal.
	if _, _, err := svc.ExchangeGoogleLoginCode(code); !errors.Is(err, ErrInvalidGoogleLoginCode) {
		t.Fatalf("replay: err=%v, mau ErrInvalidGoogleLoginCode", err)
	}
}

// Kode kedaluwarsa ditolak dengan error generik yang sama.
func TestGoogleLoginCodeExpiredRejected(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	oauth := &fakeOAuthSvc{info: &GoogleUserInfo{
		ID: "gid-exp", Email: "exp@example.com", EmailVerified: true, Name: "Exp",
	}}
	svc, _, codeRepo, _ := newGoogleCodeSvc(oauth)
	code, err := svc.GoogleLogin("oauth-code")
	if err != nil {
		t.Fatal(err)
	}
	codeRepo.rows[hashToken(code)].ExpiresAt = time.Now().Add(-time.Second)
	if _, _, err := svc.ExchangeGoogleLoginCode(code); !errors.Is(err, ErrInvalidGoogleLoginCode) {
		t.Fatalf("kode kedaluwarsa: err=%v, mau ErrInvalidGoogleLoginCode", err)
	}
}

// Kode user A menghasilkan sesi user A, bukan user B, walau kode B
// juga sedang beredar.
func TestGoogleLoginCodeBindsToOwnUser(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	oauth := &fakeOAuthSvc{info: &GoogleUserInfo{
		ID: "gid-a", Email: "a@example.com", EmailVerified: true, Name: "A",
	}}
	svc, users, _, _ := newGoogleCodeSvc(oauth)
	codeA, err := svc.GoogleLogin("oauth-a")
	if err != nil {
		t.Fatal(err)
	}
	oauth.info = &GoogleUserInfo{
		ID: "gid-b", Email: "b@example.com", EmailVerified: true, Name: "B",
	}
	codeB, err := svc.GoogleLogin("oauth-b")
	if err != nil {
		t.Fatal(err)
	}
	if codeA == codeB {
		t.Fatal("kode A dan B sama")
	}
	userA, _ := users.FindByEmail("a@example.com")
	userB, _ := users.FindByEmail("b@example.com")

	accessA, _, err := svc.ExchangeGoogleLoginCode(codeA)
	if err != nil {
		t.Fatal(err)
	}
	if got := jwtUserID(t, accessA); got != userA.ID || got == userB.ID {
		t.Fatalf("kode A menghasilkan sesi user %d, mau %d (bukan %d)", got, userA.ID, userB.ID)
	}
	accessB, _, err := svc.ExchangeGoogleLoginCode(codeB)
	if err != nil {
		t.Fatal(err)
	}
	if got := jwtUserID(t, accessB); got != userB.ID {
		t.Fatalf("kode B menghasilkan sesi user %d, mau %d", got, userB.ID)
	}
}

// Race: banyak exchange bersamaan atas kode yang sama, tepat satu
// yang menang.
func TestGoogleLoginCodeConcurrentExchangeOnlyOneWins(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	oauth := &fakeOAuthSvc{info: &GoogleUserInfo{
		ID: "gid-race", Email: "race@example.com", EmailVerified: true, Name: "Race",
	}}
	svc, _, _, _ := newGoogleCodeSvc(oauth)
	code, err := svc.GoogleLogin("oauth-code")
	if err != nil {
		t.Fatal(err)
	}
	const attempts = 8
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := svc.ExchangeGoogleLoginCode(code)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrInvalidGoogleLoginCode) {
			t.Fatalf("error tak terduga saat race: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d exchange menang, mau tepat 1", wins)
	}
}
