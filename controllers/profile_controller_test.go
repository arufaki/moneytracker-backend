package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"money-tracker-ai/models"
	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type fakeProfileUserRepo struct{ user *models.User }

func (f *fakeProfileUserRepo) FindByID(id uint) (*models.User, error) {
	cp := *f.user
	return &cp, nil
}
func (f *fakeProfileUserRepo) FindByEmail(string) (*models.User, error) {
	return nil, errors.New("unused")
}
func (f *fakeProfileUserRepo) FindByGoogleID(string) (*models.User, error) {
	return nil, errors.New("unused")
}
func (f *fakeProfileUserRepo) Create(*models.User) error { return errors.New("unused") }
func (f *fakeProfileUserRepo) Update(*models.User) error { return errors.New("unused") }
func (f *fakeProfileUserRepo) UpdateFields(id uint, fields map[string]interface{}) error {
	if v, ok := fields["name"]; ok {
		f.user.Name = v.(string)
	}
	if v, ok := fields["avatar_url"]; ok {
		f.user.AvatarURL = v.(string)
	}
	return nil
}

type fakeAvatarStore struct {
	putErr     error
	lastUserID uint
	lastData   []byte
}

func (f *fakeAvatarStore) PutAvatar(_ context.Context, userID uint, data []byte) (string, error) {
	f.lastUserID = userID
	f.lastData = data
	if f.putErr != nil {
		return "", f.putErr
	}
	return "https://cdn.example.com/avatars/1/x.jpg", nil
}
func (f *fakeAvatarStore) DeleteByPublicURL(context.Context, string) error { return nil }

func profileRouter(repo *fakeProfileUserRepo, store *fakeAvatarStore) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	ctrl := NewProfileController(services.NewProfileService(repo, store))
	auth := func(c *gin.Context) { c.Set("userID", uint(1)); c.Next() }
	r.GET("/api/profile", auth, ctrl.GetProfile)
	r.PATCH("/api/profile", auth, ctrl.UpdateProfile)
	r.POST("/api/profile/avatar", auth, ctrl.UploadAvatar)
	r.DELETE("/api/profile/avatar", auth, ctrl.DeleteAvatar)
	return r
}

func newRepo() *fakeProfileUserRepo {
	return &fakeProfileUserRepo{user: &models.User{
		ID: 1, Name: "Fura", Email: "fura@example.com", AvatarURL: "",
		IsVerified: true, CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}}
}

func TestGetProfileShape(t *testing.T) {
	r := profileRouter(newRepo(), &fakeAvatarStore{})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/profile", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	var body map[string]map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	data := body["data"]
	wantKeys := []string{"id", "name", "email", "avatar_url", "is_verified", "created_at"}
	if len(data) != len(wantKeys) {
		t.Errorf("keys=%v", data)
	}
	for _, k := range wantKeys {
		if _, ok := data[k]; !ok {
			t.Errorf("field %q hilang dari %v", k, data)
		}
	}
	if data["avatar_url"] != "" || data["email"] != "fura@example.com" {
		t.Errorf("data=%v", data)
	}
}

func TestPatchProfileIgnoresEmail(t *testing.T) {
	repo := newRepo()
	r := profileRouter(repo, &fakeAvatarStore{})
	req := httptest.NewRequest(http.MethodPatch, "/api/profile",
		strings.NewReader(`{"name":"  Nama Baru  ","email":"jahat@example.com","is_verified":false}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	if repo.user.Name != "Nama Baru" {
		t.Errorf("name=%q", repo.user.Name)
	}
	if repo.user.Email != "fura@example.com" || !repo.user.IsVerified {
		t.Errorf("email/is_verified ikut berubah: %+v", repo.user)
	}

	// Nama kosong / terlalu panjang -> 400.
	for _, payload := range []string{`{"name":"   "}`, `{"name":"` + strings.Repeat("a", 101) + `"}`, `{}`} {
		req := httptest.NewRequest(http.MethodPatch, "/api/profile", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("payload %s: status %d", payload, w.Code)
		}
	}
}

func multipartUpload(t *testing.T, content []byte) (*http.Request, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "foto.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/profile/avatar", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req, ""
}

func TestUploadAvatarErrors(t *testing.T) {
	// Bukan gambar -> 400.
	r := profileRouter(newRepo(), &fakeAvatarStore{})
	req, _ := multipartUpload(t, []byte("bukan gambar"))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("non-gambar: status %d body %s", w.Code, w.Body)
	}

	// Lebih dari 2 MiB -> 413.
	big := make([]byte, services.MaxAvatarBytes+1)
	req, _ = multipartUpload(t, big)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("terlalu besar: status %d body %s", w.Code, w.Body)
	}

	// Storage belum terkonfigurasi -> 503 pesan Indonesia, profil utuh.
	repo := newRepo()
	r = profileRouter(repo, &fakeAvatarStore{putErr: services.ErrStorageNotConfigured})
	// JPEG 1x1 valid minimal dari encoder stdlib tidak tersedia di sini;
	// pakai magic + payload akan gagal di proses gambar sebelum storage.
	// Jadi uji 503 lewat gambar PNG valid kecil hasil fixture base64.
	png1x1 := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R',
		0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1F, 0x15, 0xC4, 0x89,
		0, 0, 0, 10, 'I', 'D', 'A', 'T', 0x78, 0x9C, 0x63, 0, 1, 0, 0, 5, 0, 1,
		0x0D, 0x0A, 0x2D, 0xB4, 0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xAE, 0x42, 0x60, 0x82,
	}
	req, _ = multipartUpload(t, png1x1)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("belum terkonfigurasi: status %d body %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "penyimpanan foto belum dikonfigurasi") {
		t.Errorf("pesan 503: %s", w.Body)
	}
	if repo.user.AvatarURL != "" {
		t.Errorf("avatar_url berubah: %q", repo.user.AvatarURL)
	}
}

func TestDeleteAvatarIdempotent(t *testing.T) {
	r := profileRouter(newRepo(), &fakeAvatarStore{putErr: services.ErrStorageNotConfigured})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/profile/avatar", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"avatar_url":""`) {
		t.Errorf("body %s", w.Body)
	}
}
