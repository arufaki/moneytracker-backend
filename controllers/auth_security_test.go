package controllers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"money-tracker-ai/middleware"
	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type fakeAuthService struct {
	loginErr   error
	googleErr  error
	googleHits int
	refreshErr error
}

func (f *fakeAuthService) Register(string, string, string) error { return nil }
func (f *fakeAuthService) VerifyEmail(string) error              { return nil }
func (f *fakeAuthService) Login(string, string) (string, string, error) {
	return "", "", f.loginErr
}
func (f *fakeAuthService) GoogleLogin(string) (string, string, error) {
	f.googleHits++
	return "access-token", "refresh-token", f.googleErr
}
func (f *fakeAuthService) RefreshToken(string) (string, string, error) {
	return "access-token", "refresh-token", f.refreshErr
}
func (f *fakeAuthService) Logout(string) error { return nil }

type fakeOAuthService struct{ lastState string }

func (f *fakeOAuthService) GetAuthURL(state string) string {
	f.lastState = state
	return "https://accounts.google.com/o/oauth2/auth?state=" + state
}
func (f *fakeOAuthService) ExchangeCode(string) (*services.GoogleUserInfo, error) {
	return nil, errors.New("unused")
}

func authRouter(auth *fakeAuthService, oauth *fakeOAuthService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.SecurityHeaders())
	ctrl := NewAuthController(auth, oauth)
	r.POST("/auth/login", ctrl.Login)
	r.POST("/auth/refresh", ctrl.Refresh)
	r.GET("/auth/google", ctrl.GoogleRedirect)
	r.GET("/auth/google/callback", ctrl.GoogleCallback)
	return r
}

// OAuth state: random per attempt, bound via HttpOnly cookie, required
// to match on callback (login CSRF), single-use.
func TestGoogleOAuthState(t *testing.T) {
	auth := &fakeAuthService{}
	oauth := &fakeOAuthService{}
	r := authRouter(auth, oauth)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/google", nil))
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("redirect status %d", w.Code)
	}
	if oauth.lastState == "" || oauth.lastState == "state-token" || len(oauth.lastState) < 32 {
		t.Fatalf("state tidak acak: %q", oauth.lastState)
	}
	cookies := w.Result().Cookies()
	var stateCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil || stateCookie.Value != oauth.lastState || !stateCookie.HttpOnly || !stateCookie.Secure {
		t.Fatalf("cookie state salah: %+v", stateCookie)
	}
	if loc := w.Header().Get("Location"); !strings.HasPrefix(loc, "https://accounts.google.com/") {
		t.Fatalf("redirect bukan ke Google: %s", loc)
	}

	// Callback without / with wrong state is rejected before login.
	for _, target := range []string{
		"/auth/google/callback?code=abc",
		"/auth/google/callback?code=abc&state=salah",
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(stateCookie)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, mau 400", target, w.Code)
		}
	}
	if auth.googleHits != 0 {
		t.Fatal("GoogleLogin terpanggil walau state tidak cocok")
	}

	// Correct state: login proceeds, redirect goes to the fixed
	// FRONTEND_URL destination even if attacker adds redirect params.
	t.Setenv("FRONTEND_URL", "https://moneytracker-frontend-five.vercel.app")
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/auth/google/callback?code=abc&state="+oauth.lastState+"&redirect=https://evil.example.com&next=//evil.example.com", nil)
	req.AddCookie(stateCookie)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("callback status %d body %s", w.Code, w.Body)
	}
	loc := w.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://moneytracker-frontend-five.vercel.app/auth-callback?access_token=") {
		t.Fatalf("open redirect / tujuan salah: %s", loc)
	}
	if strings.Contains(loc, "evil.example.com") {
		t.Fatalf("parameter penyerang bocor ke Location: %s", loc)
	}
	// State cookie cleared (single-use) and refresh cookie set safely.
	setCookie := strings.Join(w.Header().Values("Set-Cookie"), "\n")
	if !strings.Contains(setCookie, "oauth_state=;") && !strings.Contains(setCookie, "oauth_state=") {
		t.Errorf("cookie state tidak dibersihkan: %s", setCookie)
	}
	if !strings.Contains(setCookie, "refresh_token=") || !strings.Contains(setCookie, "HttpOnly") ||
		!strings.Contains(setCookie, "Secure") || !strings.Contains(setCookie, "SameSite=Lax") {
		t.Errorf("cookie refresh tidak aman: %s", setCookie)
	}
}

// Internal errors must not leak detail to clients; known user-facing
// errors keep their message/status.
func TestAuthErrorSanitization(t *testing.T) {
	secretDetail := "pq: password authentication failed for user dbadmin host=10.0.0.5"
	auth := &fakeAuthService{loginErr: errors.New(secretDetail)}
	r := authRouter(auth, &fakeOAuthService{})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/login",
		strings.NewReader(`{"email":"a@example.com","password":"rahasia123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, mau 500", w.Code)
	}
	if strings.Contains(w.Body.String(), "dbadmin") || strings.Contains(w.Body.String(), "10.0.0.5") {
		t.Fatalf("detail internal bocor: %s", w.Body)
	}

	auth.loginErr = services.ErrInvalidCredentials
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/auth/login",
		strings.NewReader(`{"email":"a@example.com","password":"salah"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "invalid email or password") {
		t.Fatalf("error kredensial: status %d body %s", w.Code, w.Body)
	}

	// Oversized password rejected by binding before bcrypt.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/auth/login",
		strings.NewReader(`{"email":"a@example.com","password":"`+strings.Repeat("x", 500)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("password raksasa: status %d, mau 400", w.Code)
	}
}

// Cookie-authenticated refresh cannot be triggered cross-site: it needs
// the custom header a form/simple request cannot set, and an allowed
// Origin when present.
func TestRefreshCookieCSRF(t *testing.T) {
	auth := &fakeAuthService{}
	r := authRouter(auth, &fakeOAuthService{})

	do := func(headers map[string]string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/auth/refresh", strings.NewReader(""))
		req.AddCookie(&http.Cookie{Name: refreshCookieName, Value: "token"})
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		r.ServeHTTP(w, req)
		return w.Code
	}

	if code := do(nil); code != http.StatusForbidden {
		t.Errorf("tanpa X-Requested-With: status %d, mau 403", code)
	}
	if code := do(map[string]string{
		"X-Requested-With": "XMLHttpRequest",
		"Origin":           "https://evil.example.com",
	}); code != http.StatusForbidden {
		t.Errorf("origin jahat: status %d, mau 403", code)
	}
	if code := do(map[string]string{
		"X-Requested-With": "XMLHttpRequest",
		"Origin":           "https://moneytracker-frontend-five.vercel.app",
	}); code != http.StatusOK {
		t.Errorf("origin sah: status %d, mau 200", code)
	}
}
