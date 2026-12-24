package services

import (
	"testing"
	"time"

	"money-tracker-ai/models"
	"money-tracker-ai/repositories"

	"gorm.io/gorm"
)

// fakeRefreshRepo: RefreshTokenRepository in-memory untuk menguji
// grace period rotasi tanpa database.
type fakeRefreshRepo struct {
	rows map[string]*models.RefreshToken
}

func newFakeRefreshRepo() *fakeRefreshRepo {
	return &fakeRefreshRepo{rows: make(map[string]*models.RefreshToken)}
}

func (f *fakeRefreshRepo) Create(rt *models.RefreshToken) error {
	f.rows[rt.Token] = rt
	return nil
}

func (f *fakeRefreshRepo) FindByToken(hashedToken string) (*models.RefreshToken, error) {
	rt, ok := f.rows[hashedToken]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return rt, nil
}

func (f *fakeRefreshRepo) Update(rt *models.RefreshToken) error {
	f.rows[rt.Token] = rt
	return nil
}

func (f *fakeRefreshRepo) DeleteByToken(hashedToken string) error {
	delete(f.rows, hashedToken)
	return nil
}

func (f *fakeRefreshRepo) DeleteByUserID(userID uint) error {
	for k, rt := range f.rows {
		if rt.UserID == userID {
			delete(f.rows, k)
		}
	}
	return nil
}

var _ repositories.RefreshTokenRepository = (*fakeRefreshRepo)(nil)

func TestRefreshTokenGracePeriod(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	repo := newFakeRefreshRepo()
	svc := &authService{refreshRepo: repo}

	_, oldRefresh, err := svc.issueTokens(1)
	if err != nil {
		t.Fatalf("issueTokens gagal: %v", err)
	}

	// Rotasi pertama: sukses, token lama masih ada dengan expiry singkat.
	_, newRefresh, err := svc.RefreshToken(oldRefresh)
	if err != nil {
		t.Fatalf("rotasi pertama gagal: %v", err)
	}
	if newRefresh == oldRefresh {
		t.Fatal("token baru harus berbeda dari token lama")
	}

	// Retry dengan token lama dalam masa grace (respons hilang):
	// tetap sukses, bukan 401.
	if _, _, err := svc.RefreshToken(oldRefresh); err != nil {
		t.Fatalf("retry token lama dalam grace gagal: %v", err)
	}

	// Setelah masa grace habis: token lama ditolak.
	rt, err := repo.FindByToken(hashToken(oldRefresh))
	if err != nil {
		t.Fatalf("token lama harus masih ada di repo: %v", err)
	}
	rt.ExpiresAt = time.Now().Add(-time.Minute)
	if _, _, err := svc.RefreshToken(oldRefresh); err == nil {
		t.Fatal("token lama kedaluwarsa harus ditolak")
	}

	// Token baru hasil rotasi tetap berlaku.
	if _, _, err := svc.RefreshToken(newRefresh); err != nil {
		t.Fatalf("token baru hasil rotasi harus berlaku: %v", err)
	}
}
