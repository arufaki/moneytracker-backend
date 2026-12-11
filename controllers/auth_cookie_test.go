package controllers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestSetRefreshCookieAttributes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	setRefreshCookie(c, "test-refresh-token")

	cookie := w.Header().Get("Set-Cookie")
	for _, want := range []string{
		"refresh_token=test-refresh-token",
		"Path=/auth/",
		"HttpOnly",
		"Secure",
		"SameSite=None",
		"Max-Age=604800", // 7 hari, default REFRESH_TOKEN_EXPIRY_DAYS
	} {
		if !strings.Contains(cookie, want) {
			t.Fatalf("expected Set-Cookie to contain %q, got %q", want, cookie)
		}
	}
}

func TestClearRefreshCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	clearRefreshCookie(c)

	cookie := w.Header().Get("Set-Cookie")
	if !strings.Contains(cookie, "refresh_token=") || !strings.Contains(cookie, "Max-Age=0") {
		t.Fatalf("expected expired refresh_token cookie, got %q", cookie)
	}
}
