package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestSecurityHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(SecurityHeaders())
	ok := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": "<script>alert(1)</script>"}) }
	r.GET("/api/profile", ok)
	r.GET("/auth/refresh", ok)
	r.GET("/swagger/index.html", ok)
	r.GET("/", ok)

	for _, path := range []string{"/api/profile", "/auth/refresh", "/"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		h := w.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: nosniff hilang: %v", path, h)
		}
		if h.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: X-Frame-Options=%q", path, h.Get("X-Frame-Options"))
		}
		if !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: CSP=%q", path, h.Get("Content-Security-Policy"))
		}
		if h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: Referrer-Policy=%q", path, h.Get("Referrer-Policy"))
		}
		// User data in JSON must stay JSON, never sniffed as HTML.
		if ct := h.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s: Content-Type=%q", path, ct)
		}
	}

	// Auth/profile responses must not be cached.
	for _, path := range []string{"/api/profile", "/auth/refresh"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control=%q, mau no-store", path, w.Header().Get("Cache-Control"))
		}
	}

	// Swagger UI keeps working (no deny-all CSP) but still gets nosniff.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil))
	if w.Header().Get("Content-Security-Policy") != "" {
		t.Errorf("swagger tidak boleh kena CSP deny-all: %q", w.Header().Get("Content-Security-Policy"))
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("swagger tetap harus nosniff")
	}
}

func TestCORSRejectsAttackerPreviewOrigin(t *testing.T) {
	// Anyone can deploy a Vercel project named moneytracker-frontend-*
	// under their own account; only this project's team previews and
	// the exact production/local origins may receive credentialed CORS.
	cases := map[string]bool{
		"https://moneytracker-frontend-five.vercel.app":                              true,
		"https://moneytracker-frontend-abc123-alfakih-anggi-s-projects.vercel.app":   true,
		"https://moneytracker-frontend-git-main-alfakih-anggi-s-projects.vercel.app": true,
		"https://moneytracker-frontend-evil.vercel.app":                              false,
		"https://moneytracker-frontend-abc123-attacker-team.vercel.app":              false,
		"https://moneytracker-frontend-five.vercel.app.evil.example.com":             false,
		"http://moneytracker-frontend-five.vercel.app":                               false,
		"https://evil.example.com":                                                   false,
		"":                                                                           false,
		"null":                                                                       false,
	}
	for origin, want := range cases {
		if got := AllowedOrigin(origin); got != want {
			t.Errorf("AllowedOrigin(%q)=%v, mau %v", origin, got, want)
		}
	}

	// Preflight from an attacker origin gets no CORS grant at all.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS())
	r.POST("/api/profile/avatar", func(c *gin.Context) { c.Status(http.StatusOK) })
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/api/profile/avatar", nil)
	req.Header.Set("Origin", "https://moneytracker-frontend-evil.vercel.app")
	req.Header.Set("Access-Control-Request-Method", "POST")
	r.ServeHTTP(w, req)
	if w.Header().Get("Access-Control-Allow-Origin") != "" ||
		w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("preflight penyerang dapat grant CORS: %v", w.Header())
	}
}

func TestUserRateLimiterPerUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		// Stand-in for JWTAuth: user from header for the test.
		var id uint
		fmt.Sscanf(c.GetHeader("X-Test-User"), "%d", &id)
		c.Set("userID", id)
		c.Next()
	})
	r.POST("/api/profile/avatar", UserRateLimiter(3, time.Minute), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	do := func(user string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/profile/avatar", nil)
		req.Header.Set("X-Test-User", user)
		req.RemoteAddr = "203.0.113.7:1234" // same IP for everyone
		r.ServeHTTP(w, req)
		return w
	}

	for i := 0; i < 3; i++ {
		if w := do("1"); w.Code != http.StatusOK {
			t.Fatalf("request %d user 1: status %d", i+1, w.Code)
		}
	}
	w := do("1")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("request ke-4 user 1: status %d, mau 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 harus membawa Retry-After")
	}
	// A different user behind the same IP has an independent bucket.
	if w := do("2"); w.Code != http.StatusOK {
		t.Errorf("user 2 ikut terblokir: status %d", w.Code)
	}
}

func TestIPRateLimiterAndClientIPOnVercel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/auth/login", RateLimiter(2, time.Minute), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	do := func(xff string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.RemoteAddr = "203.0.113.7:1234"
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		r.ServeHTTP(w, req)
		return w.Code
	}
	if do("") != http.StatusOK || do("") != http.StatusOK {
		t.Fatal("dua request pertama harus lolos")
	}
	if do("") != http.StatusTooManyRequests {
		t.Fatal("request ketiga harus 429")
	}

	// On Vercel the edge-set header wins over a spoofed X-Forwarded-For.
	t.Setenv("VERCEL", "1")
	r2 := gin.New()
	r2.POST("/auth/login", RateLimiter(1, time.Minute), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	do2 := func(spoofedXFF, vercelIP string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.RemoteAddr = "203.0.113.7:1234"
		req.Header.Set("X-Forwarded-For", spoofedXFF)
		req.Header.Set("X-Vercel-Forwarded-For", vercelIP)
		r2.ServeHTTP(w, req)
		return w.Code
	}
	if do2("1.1.1.1", "198.51.100.9") != http.StatusOK {
		t.Fatal("request pertama harus lolos")
	}
	// Rotating the spoofed XFF must not mint a fresh bucket.
	if do2("2.2.2.2", "198.51.100.9") != http.StatusTooManyRequests {
		t.Fatal("XFF palsu berhasil memutar bucket rate limit")
	}
	// A genuinely different client IP still gets through.
	if do2("1.1.1.1", "198.51.100.10") != http.StatusOK {
		t.Fatal("IP klien berbeda ikut terblokir")
	}
}

func TestLoginAttemptLimiterPerEmailIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/auth/login", LoginAttemptLimiter(2, time.Minute), func(c *gin.Context) {
		// Handler must still see the full body after the limiter read it.
		var payload map[string]string
		if err := c.ShouldBindJSON(&payload); err != nil || payload["email"] == "" {
			c.Status(http.StatusBadRequest)
			return
		}
		c.Status(http.StatusOK)
	})

	do := func(email, ip string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/auth/login",
			strings.NewReader(`{"email":"`+email+`","password":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":1234"
		r.ServeHTTP(w, req)
		return w.Code
	}

	if do("korban@example.com", "203.0.113.1") != http.StatusOK ||
		do("KORBAN@example.com", "203.0.113.1") != http.StatusOK {
		t.Fatal("dua percobaan pertama harus lolos (email case-insensitive)")
	}
	if do("korban@example.com", "203.0.113.1") != http.StatusTooManyRequests {
		t.Fatal("percobaan ketiga email+IP sama harus 429")
	}
	// Same email from another network is not locked out (no victim DoS),
	// and another email from the same IP has its own bucket.
	if do("korban@example.com", "203.0.113.2") != http.StatusOK {
		t.Error("email sama dari IP lain ikut terblokir")
	}
	if do("lain@example.com", "203.0.113.1") != http.StatusOK {
		t.Error("email lain dari IP sama ikut terblokir")
	}
}
