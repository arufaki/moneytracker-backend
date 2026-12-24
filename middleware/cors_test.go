package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestCORS(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS())
	r.GET("/ping", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })

	t.Run("allowed origin gets Access-Control-Allow-Origin", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("Origin", "https://moneytracker-frontend-five.vercel.app")
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://moneytracker-frontend-five.vercel.app" {
			t.Fatalf("expected ACAO header for allowed origin, got %q", got)
		}
	})

	t.Run("preview deployment origin is allowed", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("Origin", "https://moneytracker-frontend-abc123-alfakih-anggi-s-projects.vercel.app")
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Origin"); got == "" {
			t.Fatal("expected ACAO header for preview origin, got none")
		}
	})

	t.Run("unknown origin gets no Access-Control-Allow-Origin", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("Origin", "https://evil.example.com")
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("expected no ACAO header for unknown origin, got %q", got)
		}
	})

	t.Run("preflight from allowed origin returns 204 with allow headers", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodOptions, "/ping", nil)
		req.Header.Set("Origin", "http://localhost:5173")
		req.Header.Set("Access-Control-Request-Method", "GET")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusNoContent {
			t.Fatalf("expected 204 for preflight, got %d", w.Code)
		}
		if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "PATCH") {
			t.Fatalf("expected Allow-Methods to include PATCH for profile update, got %q", got)
		}
	})

	t.Run("allowed origin gets Access-Control-Allow-Credentials", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("Origin", "https://moneytracker-frontend-five.vercel.app")
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
			t.Fatalf("expected Allow-Credentials true for allowed origin, got %q", got)
		}
	})

	t.Run("unknown origin gets no Access-Control-Allow-Credentials", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("Origin", "https://evil.example.com")
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "" {
			t.Fatalf("expected no Allow-Credentials for unknown origin, got %q", got)
		}
	})

	t.Run("preflight allows X-Requested-With and credentials", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodOptions, "/ping", nil)
		req.Header.Set("Origin", "http://localhost:5173")
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "X-Requested-With")
		r.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "X-Requested-With") {
			t.Fatalf("expected Allow-Headers to include X-Requested-With, got %q", got)
		}
		if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
			t.Fatalf("expected Allow-Credentials true for preflight, got %q", got)
		}
	})
}
