package services

import (
	"errors"
	"strings"
	"testing"
	"time"

	"money-tracker-ai/models"

	"gorm.io/gorm"
)

// --- fakes ---

type fakeEmailVerifRepo struct{ stored *models.EmailVerification }

func (f *fakeEmailVerifRepo) Create(ev *models.EmailVerification) error {
	cp := *ev
	f.stored = &cp
	return nil
}
func (f *fakeEmailVerifRepo) FindByToken(token string) (*models.EmailVerification, error) {
	if f.stored != nil && f.stored.Token == token {
		cp := *f.stored
		return &cp, nil
	}
	return nil, gorm.ErrRecordNotFound
}
func (f *fakeEmailVerifRepo) DeleteByUserID(uint) error { f.stored = nil; return nil }

type memRefreshRepo struct{ stored *models.RefreshToken }

func (f *memRefreshRepo) Create(rt *models.RefreshToken) error {
	cp := *rt
	f.stored = &cp
	return nil
}
func (f *memRefreshRepo) FindByToken(token string) (*models.RefreshToken, error) {
	if f.stored != nil && f.stored.Token == token {
		cp := *f.stored
		return &cp, nil
	}
	return nil, gorm.ErrRecordNotFound
}
func (f *memRefreshRepo) Update(rt *models.RefreshToken) error {
	cp := *rt
	f.stored = &cp
	return nil
}
func (f *memRefreshRepo) DeleteByToken(string) error { f.stored = nil; return nil }
func (f *memRefreshRepo) DeleteByUserID(uint) error  { f.stored = nil; return nil }

type fakeEmailSvc struct{ sentToken string }

func (f *fakeEmailSvc) SendVerificationEmail(to, name, token string) error {
	f.sentToken = token
	return nil
}

type fakeOAuthSvc struct{ info *GoogleUserInfo }

func (f *fakeOAuthSvc) GetAuthURL(state string) string {
	return "https://accounts.google.com/?state=" + state
}
func (f *fakeOAuthSvc) ExchangeCode(string) (*GoogleUserInfo, error) {
	return f.info, nil
}

// fullFakeUserRepo supports the auth flows (the profile fake only
// implements FindByID/UpdateFields).
type fullFakeUserRepo struct {
	byEmail  map[string]*models.User
	byGoogle map[string]*models.User
	nextID   uint
}

func newFullFakeUserRepo() *fullFakeUserRepo {
	return &fullFakeUserRepo{
		byEmail:  map[string]*models.User{},
		byGoogle: map[string]*models.User{},
		nextID:   1,
	}
}
func (f *fullFakeUserRepo) FindByID(id uint) (*models.User, error) {
	for _, u := range f.byEmail {
		if u.ID == id {
			cp := *u
			return &cp, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}
func (f *fullFakeUserRepo) FindByEmail(email string) (*models.User, error) {
	if u, ok := f.byEmail[strings.ToLower(email)]; ok {
		cp := *u
		return &cp, nil
	}
	return nil, gorm.ErrRecordNotFound
}
func (f *fullFakeUserRepo) FindByGoogleID(gid string) (*models.User, error) {
	if u, ok := f.byGoogle[gid]; ok {
		cp := *u
		return &cp, nil
	}
	return nil, gorm.ErrRecordNotFound
}
func (f *fullFakeUserRepo) Create(u *models.User) error {
	u.ID = f.nextID
	f.nextID++
	cp := *u
	f.byEmail[strings.ToLower(u.Email)] = &cp
	if u.GoogleID != nil {
		f.byGoogle[*u.GoogleID] = &cp
	}
	return nil
}
func (f *fullFakeUserRepo) Update(u *models.User) error {
	cp := *u
	f.byEmail[strings.ToLower(u.Email)] = &cp
	if u.GoogleID != nil {
		f.byGoogle[*u.GoogleID] = &cp
	}
	return nil
}
func (f *fullFakeUserRepo) UpdateFields(uint, map[string]interface{}) error {
	return errors.New("unused")
}

func newAuthSvcForTest(oauth OAuthService) (AuthService, *fullFakeUserRepo, *fakeEmailVerifRepo, *fakeEmailSvc) {
	users := newFullFakeUserRepo()
	evRepo := &fakeEmailVerifRepo{}
	emailSvc := &fakeEmailSvc{}
	svc := NewAuthService(users, evRepo, &memRefreshRepo{}, newMemGoogleLoginCodeRepo(), emailSvc, oauth)
	return svc, users, evRepo, emailSvc
}

// Verification tokens must be stored hashed: a DB leak must not yield
// usable verification links, while the emailed raw token still works.
func TestVerificationTokenStoredHashed(t *testing.T) {
	svc, _, evRepo, emailSvc := newAuthSvcForTest(&fakeOAuthSvc{})
	if err := svc.Register("baru@example.com", "Baru", "rahasia123"); err != nil {
		t.Fatal(err)
	}
	if emailSvc.sentToken == "" {
		t.Fatal("token verifikasi tidak terkirim")
	}
	if evRepo.stored == nil || evRepo.stored.Token == emailSvc.sentToken {
		t.Fatal("token verifikasi tersimpan plaintext di DB")
	}
	if evRepo.stored.Token != hashToken(emailSvc.sentToken) {
		t.Fatal("yang tersimpan bukan hash token verifikasi")
	}
	// Raw token from the email verifies; the stored hash itself does not.
	if err := svc.VerifyEmail(evRepo.stored.Token); err == nil {
		t.Error("hash tersimpan bisa dipakai sebagai token verifikasi")
	}
	if err := svc.VerifyEmail(emailSvc.sentToken); err != nil {
		t.Errorf("token mentah dari email gagal verifikasi: %v", err)
	}
}

// Google login must not link/create accounts for unverified emails:
// otherwise an unverified Google account carrying a victim's email
// takes over the victim's password account.
func TestGoogleLoginRequiresVerifiedEmail(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")

	unverified := &fakeOAuthSvc{info: &GoogleUserInfo{
		ID: "gid-1", Email: "korban@example.com", EmailVerified: false, Name: "Penyerang",
	}}
	svc, users, _, _ := newAuthSvcForTest(unverified)
	// Victim already has a password account with that email.
	_ = users.Create(&models.User{Email: "korban@example.com", Name: "Korban", IsVerified: true})
	if _, err := svc.GoogleLogin("code"); !errors.Is(err, ErrGoogleEmailNotVerified) {
		t.Fatalf("email google belum terverifikasi: err=%v", err)
	}
	if _, err := users.FindByGoogleID("gid-1"); err == nil {
		t.Fatal("akun korban ter-link ke Google penyerang")
	}

	verified := &fakeOAuthSvc{info: &GoogleUserInfo{
		ID: "gid-2", Email: "baru@example.com", EmailVerified: true, Name: "Baru",
	}}
	svc2, _, _, _ := newAuthSvcForTest(verified)
	loginCode, err := svc2.GoogleLogin("code")
	if err != nil || len(loginCode) != 64 {
		t.Fatalf("google login terverifikasi gagal: err=%v", err)
	}
	access, refresh, err := svc2.ExchangeGoogleLoginCode(loginCode)
	if err != nil || access == "" || refresh == "" {
		t.Fatalf("exchange kode login gagal: err=%v", err)
	}
}

// Signing must fail closed without JWT_SECRET (no known-secret tokens).
func TestIssueJWTFailsWithoutSecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	t.Setenv("DATABASE_URL", "")
	svc := &authService{}
	if _, err := svc.issueJWT(1); err == nil {
		t.Fatal("issueJWT berhasil tanpa JWT_SECRET")
	}
}

// Refresh rotation: the old token's expiry is cut to the grace window
// and a fresh token is issued; logout revokes the presented token.
func TestRefreshRotationAndLogoutRevoke(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	users := newFullFakeUserRepo()
	refreshRepo := &memRefreshRepo{}
	svc := NewAuthService(users, &fakeEmailVerifRepo{}, refreshRepo, newMemGoogleLoginCodeRepo(), &fakeEmailSvc{}, &fakeOAuthSvc{})

	raw, hashed := generateRefreshTokenPair()
	refreshRepo.stored = &models.RefreshToken{
		UserID: 1, Token: hashed, ExpiresAt: time.Now().Add(7 * 24 * time.Hour),
	}
	access, newRefresh, err := svc.RefreshToken(raw)
	if err != nil || access == "" || newRefresh == "" || newRefresh == raw {
		t.Fatalf("refresh gagal/rotasi tidak terjadi: err=%v", err)
	}
	if refreshRepo.stored.Token == hashed {
		t.Fatal("token refresh lama masih yang tersimpan setelah rotasi")
	}

	if err := svc.Logout(newRefresh); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.RefreshToken(newRefresh); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("token setelah logout masih bisa dipakai: err=%v", err)
	}
}
