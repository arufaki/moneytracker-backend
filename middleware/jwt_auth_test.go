package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

func jwtRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/profile", JWTAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"user_id": c.MustGet("userID")})
	})
	return r
}

func signToken(t *testing.T, secret string, claims jwt.MapClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func doAuth(r *gin.Engine, token string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/profile", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r.ServeHTTP(w, req)
	return w
}

func TestJWTAuthValidToken(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	token := signToken(t, "test-secret", jwt.MapClaims{
		"user_id": 42,
		"exp":     time.Now().Add(15 * time.Minute).Unix(),
	})
	if w := doAuth(jwtRouter(), token); w.Code != http.StatusOK {
		t.Fatalf("token valid ditolak: %d %s", w.Code, w.Body)
	}
}

// Regression: JWT_SECRET unset must fail closed. Previously both the
// signer and verifier fell back to the hardcoded "defaultsecret", so
// anyone could forge a token for any user_id in that configuration.
func TestJWTAuthFailsClosedWithoutSecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	t.Setenv("DATABASE_URL", "")
	forged := signToken(t, "defaultsecret", jwt.MapClaims{
		"user_id": 1,
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	w := doAuth(jwtRouter(), forged)
	if w.Code == http.StatusOK {
		t.Fatal("token palsu dengan secret default diterima saat JWT_SECRET kosong")
	}
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, mau 500 (fail closed)", w.Code)
	}
}

func TestJWTAuthRejectsBadTokens(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	r := jwtRouter()
	exp := time.Now().Add(time.Hour).Unix()

	cases := map[string]string{
		"salah secret": signToken(t, "secret-penyerang", jwt.MapClaims{"user_id": 1, "exp": exp}),
		"tanpa exp":    signToken(t, "test-secret", jwt.MapClaims{"user_id": 1}),
		"sudah expired": signToken(t, "test-secret", jwt.MapClaims{
			"user_id": 1, "exp": time.Now().Add(-time.Hour).Unix()}),
		"user_id nol":     signToken(t, "test-secret", jwt.MapClaims{"user_id": 0, "exp": exp}),
		"user_id negatif": signToken(t, "test-secret", jwt.MapClaims{"user_id": -1, "exp": exp}),
		"user_id pecahan": signToken(t, "test-secret", jwt.MapClaims{"user_id": 1.5, "exp": exp}),
		"user_id string":  signToken(t, "test-secret", jwt.MapClaims{"user_id": "1", "exp": exp}),
		"bukan jwt":       "bukan.token.jwt",
		"kosong":          "",
	}
	for name, token := range cases {
		if w := doAuth(r, token); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, mau 401", name, w.Code)
		}
	}

	// alg=none must never verify.
	noneToken, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"user_id": 1, "exp": exp,
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	if w := doAuth(r, noneToken); w.Code != http.StatusUnauthorized {
		t.Errorf("alg none: status %d, mau 401", w.Code)
	}

	// HS512 with the right secret is still rejected: only HS256 (what
	// issueJWT signs) is accepted.
	hs512, err := jwt.NewWithClaims(jwt.SigningMethodHS512, jwt.MapClaims{
		"user_id": 1, "exp": exp,
	}).SignedString([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if w := doAuth(r, hs512); w.Code != http.StatusUnauthorized {
		t.Errorf("HS512: status %d, mau 401", w.Code)
	}
}
