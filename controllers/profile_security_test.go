package controllers

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"money-tracker-ai/middleware"
	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

func jpegFixture(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{10, 120, 200, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// uploadRequest builds a multipart avatar upload with full control over
// the client-claimed filename and part Content-Type (both attacker
// controlled and must be ignored), plus extra form fields.
func uploadRequest(t *testing.T, filename, partContentType string, content []byte, extraFields map[string]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range extraFields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	header.Set("Content-Type", partContentType)
	part, err := mw.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/profile/avatar", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

// Filename, extension and declared Content-Type are never trusted:
// content is sniffed, re-encoded, and stored under a random key for
// the token's user only.
func TestUploadAvatarIgnoresClientClaims(t *testing.T) {
	store := &fakeAvatarStore{}
	r := profileRouter(newRepo(), store)

	// Path-traversal filename + lying Content-Type, valid JPEG inside:
	// accepted, stored bytes are our clean JPEG for user 1 (from token).
	w := httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequest(t, "../../etc/passwd", "text/html", jpegFixture(t),
		map[string]string{"user_id": "999", "id": "999"}))
	if w.Code != http.StatusOK {
		t.Fatalf("jpeg valid nama traversal: status %d body %s", w.Code, w.Body)
	}
	if store.lastUserID != 1 {
		t.Errorf("upload tersimpan untuk user %d, mau 1 (dari token, bukan form)", store.lastUserID)
	}
	if len(store.lastData) < 2 || store.lastData[0] != 0xFF || store.lastData[1] != 0xD8 {
		t.Error("yang disimpan bukan JPEG hasil re-encode")
	}

	// SVG script claiming to be a JPEG: rejected by content sniffing.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script></svg>`)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequest(t, "foto.jpg", "image/jpeg", svg, nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("svg menyamar jpeg: status %d, mau 400", w.Code)
	}

	// HTML renamed to .jpg with image Content-Type: rejected.
	html := []byte(`<!DOCTYPE html><script>alert(1)</script>`)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequest(t, "foto.jpg", "image/jpeg", html, nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("html menyamar jpg: status %d, mau 400", w.Code)
	}

	// JPEG with script appended: accepted only as clean re-encode.
	dirty := append(jpegFixture(t), []byte(`<script>alert(1)</script>`)...)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequest(t, "foto.jpg", "image/jpeg", dirty, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("jpeg+payload: status %d body %s", w.Code, w.Body)
	}
	if bytes.Contains(store.lastData, []byte("<script")) {
		t.Error("payload script ikut tersimpan")
	}
}

// IDOR / mass assignment: profile endpoints take no user id from the
// client; PATCH only ever changes name.
func TestProfileNoIDOROrMassAssignment(t *testing.T) {
	repo := newRepo()
	r := profileRouter(repo, &fakeAvatarStore{})

	req := httptest.NewRequest(http.MethodPatch, "/api/profile?user_id=999&id=999",
		strings.NewReader(`{"name":"Nama Aman","id":999,"user_id":999,"email":"jahat@example.com","avatar_url":"https://evil.example.com/x.jpg","is_verified":false,"password_hash":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	u := repo.user
	if u.ID != 1 || u.Name != "Nama Aman" || u.Email != "fura@example.com" ||
		u.AvatarURL != "" || !u.IsVerified || u.PasswordHash != nil {
		t.Errorf("field selain name ikut berubah: %+v", u)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type=%q", ct)
	}
}

// Bearer-only endpoints cannot be triggered cross-site: a request with
// cookies and an evil Origin but no Authorization header (what a CSRF
// form/fetch can produce) is rejected before reaching the handler.
func TestProfileEndpointsRequireBearerNotCookie(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	gin.SetMode(gin.TestMode)
	r := gin.New()
	ctrl := NewProfileController(services.NewProfileService(newRepo(), &fakeAvatarStore{}))
	api := r.Group("/api", middleware.JWTAuth())
	api.GET("/profile", ctrl.GetProfile)
	api.PATCH("/profile", ctrl.UpdateProfile)
	api.POST("/profile/avatar", ctrl.UploadAvatar)
	api.DELETE("/profile/avatar", ctrl.DeleteAvatar)

	cases := []struct {
		method, path, body, contentType string
	}{
		{http.MethodGet, "/api/profile", "", ""},
		{http.MethodPatch, "/api/profile", `{"name":"CSRF"}`, "text/plain"},
		{http.MethodDelete, "/api/profile/avatar", "", ""},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		var body *strings.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(tc.method, tc.path, body)
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		req.Header.Set("Origin", "https://evil.example.com")
		req.AddCookie(&http.Cookie{Name: "refresh_token", Value: "token-korban"})
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s tanpa bearer: status %d, mau 401", tc.method, tc.path, w.Code)
		}
	}

	// Multipart avatar upload cross-site style (no bearer): 401.
	w := httptest.NewRecorder()
	req := uploadRequest(t, "foto.jpg", "image/jpeg", jpegFixture(t), nil)
	req.Header.Set("Origin", "https://evil.example.com")
	req.AddCookie(&http.Cookie{Name: "refresh_token", Value: "token-korban"})
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("upload tanpa bearer: status %d, mau 401", w.Code)
	}
}
