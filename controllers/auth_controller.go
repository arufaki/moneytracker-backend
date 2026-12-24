package controllers

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"money-tracker-ai/middleware"
	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type AuthController struct {
	authSvc  services.AuthService
	oauthSvc services.OAuthService
}

func NewAuthController(authSvc services.AuthService, oauthSvc services.OAuthService) *AuthController {
	return &AuthController{
		authSvc:  authSvc,
		oauthSvc: oauthSvc,
	}
}

// Length bounds mirror the DB columns (email varchar(191), name
// varchar(100)); password max 72 is bcrypt's input limit, beyond which
// hashing errors out instead of storing a usable credential.
type RegisterInput struct {
	Email    string `json:"email" binding:"required,email,max=191"`
	Name     string `json:"name" binding:"required,max=100"`
	Password string `json:"password" binding:"required,min=6,max=72"`
}

type LoginInput struct {
	Email    string `json:"email" binding:"required,email,max=191"`
	Password string `json:"password" binding:"required,max=128"`
}

type RefreshInput struct {
	RefreshToken string `json:"refresh_token"`
}

const refreshCookieName = "refresh_token"

// refreshCookieMaxAgeSeconds matches REFRESH_TOKEN_EXPIRY_DAYS (default 7),
// the same lifetime the auth service stores in the DB.
func refreshCookieMaxAgeSeconds() int {
	days := 7
	if v := os.Getenv("REFRESH_TOKEN_EXPIRY_DAYS"); v != "" {
		if d, err := strconv.Atoi(v); err == nil && d > 0 {
			days = d
		}
	}
	return days * 24 * 3600
}

// setRefreshCookie stores the refresh token where JS cannot read it.
// SameSite=Lax + Secure: the backend is proxied through the frontend
// domain (vercel.json rewrites), so all API calls are same-site and the
// cookie is first-party; Lax keeps it out of cross-site requests.
// Path=/auth/ narrows it to auth.
func setRefreshCookie(c *gin.Context, token string) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(refreshCookieName, token, refreshCookieMaxAgeSeconds(), "/auth/", "", true, true)
}

func clearRefreshCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(refreshCookieName, "", -1, "/auth/", "", true, true)
}

// refreshTokenFromRequest returns the refresh token, preferring the
// HttpOnly cookie. fromCookie reports whether it came from the cookie.
// Body fallback keeps the pre-cookie frontend working during transition.
func refreshTokenFromRequest(c *gin.Context) (token string, fromCookie bool) {
	if cookie, err := c.Cookie(refreshCookieName); err == nil && cookie != "" {
		return cookie, true
	}
	var input RefreshInput
	if err := c.ShouldBindJSON(&input); err == nil && input.RefreshToken != "" {
		return input.RefreshToken, false
	}
	return "", false
}

// requireCookieCSRF enforces the CSRF defense for cookie-authenticated
// refresh/logout: the credential is ambient (auto-sent cross-site), so
// the request must carry the custom header a form post cannot set, and
// its Origin (when present) must be an allowed frontend origin.
// Body-token requests skip this: the token value itself is the secret.
func requireCookieCSRF(c *gin.Context) bool {
	if c.GetHeader("X-Requested-With") != "XMLHttpRequest" {
		return false
	}
	if origin := c.GetHeader("Origin"); origin != "" && !middleware.AllowedOrigin(origin) {
		return false
	}
	return true
}

// respondAuthError returns known user-facing errors with their status
// and hides everything else behind a generic 500 (detail to server log
// only), so DB/provider errors never leak to clients.
func respondAuthError(c *gin.Context, op string, err error) {
	switch {
	case errors.Is(err, services.ErrEmailAlreadyRegistered),
		errors.Is(err, services.ErrInvalidVerificationToken),
		errors.Is(err, services.ErrVerificationTokenExpired),
		errors.Is(err, services.ErrGoogleEmailNotVerified),
		errors.Is(err, services.ErrNameEmpty):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrInvalidCredentials),
		errors.Is(err, services.ErrEmailNotVerified),
		errors.Is(err, services.ErrUseGoogleLogin),
		errors.Is(err, services.ErrInvalidRefreshToken),
		errors.Is(err, services.ErrRefreshTokenExpired),
		errors.Is(err, services.ErrInvalidGoogleLoginCode):
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
	default:
		log.Printf("[ERROR] %s: %v", op, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
	}
}

func (ctrl *AuthController) Register(c *gin.Context) {
	var input RegisterInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body or missing required fields"})
		return
	}

	if err := ctrl.authSvc.Register(input.Email, input.Name, input.Password); err != nil {
		respondAuthError(c, "Register", err)
		return
	}

	c.JSON(http.StatusCreated, gin.H{"message": "Registration successful. Please check your email for verification link."})
}

func (ctrl *AuthController) VerifyEmail(c *gin.Context) {
	token := c.Query("token")
	if token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Verification token is required"})
		return
	}

	if err := ctrl.authSvc.VerifyEmail(token); err != nil {
		respondAuthError(c, "VerifyEmail", err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Email verified successfully. You can now login."})
}

func (ctrl *AuthController) Login(c *gin.Context) {
	var input LoginInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body or missing required fields"})
		return
	}

	access, refresh, err := ctrl.authSvc.Login(input.Email, input.Password)
	if err != nil {
		respondAuthError(c, "Login", err)
		return
	}

	setRefreshCookie(c, refresh)
	c.JSON(http.StatusOK, gin.H{
		"access_token": access,
	})
}

const oauthStateCookieName = "oauth_state"

// GoogleRedirect starts OAuth with a random state bound to this browser
// via an HttpOnly cookie. The callback must echo the same state, which
// blocks login CSRF (an attacker completing OAuth as themselves in the
// victim's browser). The redirect target is Google's fixed endpoint
// from the OAuth config; no request parameter influences it.
func (ctrl *AuthController) GoogleRedirect(c *gin.Context) {
	stateBytes := make([]byte, 32)
	if _, err := rand.Read(stateBytes); err != nil {
		log.Printf("[ERROR] GoogleRedirect state: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	state := hex.EncodeToString(stateBytes)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oauthStateCookieName, state, 600, "/auth/", "", true, true)
	c.Redirect(http.StatusTemporaryRedirect, ctrl.oauthSvc.GetAuthURL(state))
}

func (ctrl *AuthController) GoogleCallback(c *gin.Context) {
	code := c.Query("code")
	if code == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Code query parameter missing"})
		return
	}

	// State is single-use: clear the cookie whatever happens next.
	cookieState, _ := c.Cookie(oauthStateCookieName)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oauthStateCookieName, "", -1, "/auth/", "", true, true)
	queryState := c.Query("state")
	if cookieState == "" || subtle.ConstantTimeCompare([]byte(cookieState), []byte(queryState)) != 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid oauth state"})
		return
	}

	loginCode, err := ctrl.authSvc.GoogleLogin(code)
	if err != nil {
		respondAuthError(c, "GoogleCallback", err)
		return
	}

	// Fixed internal destination only: FRONTEND_URL from server config,
	// never a request parameter (no open redirect). A malformed or
	// non-http(s) value falls back to the local dev frontend.
	frontendURL := os.Getenv("FRONTEND_URL")
	if u, err := url.Parse(frontendURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		frontendURL = "http://localhost:3000"
	}
	frontendURL = strings.TrimRight(frontendURL, "/")

	// Hanya kode sekali pakai berumur 90 detik yang masuk URL: tidak
	// ada access token di query string (history/log/Referer) dan
	// tidak ada cookie refresh di respons redirect ini. Frontend
	// menukar kode lewat POST /auth/google/exchange.
	c.Header("Cache-Control", "no-store")
	redirectTarget := fmt.Sprintf("%s/auth-callback?code=%s", frontendURL, url.QueryEscape(loginCode))
	c.Redirect(http.StatusTemporaryRedirect, redirectTarget)
}

type GoogleExchangeInput struct {
	Code string `json:"code"`
}

// GoogleExchange menukar kode sekali pakai dari redirect callback
// Google menjadi sesi: access token di body JSON dan refresh token
// di cookie HttpOnly, persis atribut login biasa. Endpoint ini
// menerbitkan kredensial, jadi dilindungi seperti refresh/logout
// (header kustom + Origin allowlist) dan di-rate-limit ketat di
// routes. Kode salah, kedaluwarsa, sudah dipakai, atau salah format
// semuanya menerima error generik yang sama.
func (ctrl *AuthController) GoogleExchange(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !requireCookieCSRF(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Invalid request origin"})
		return
	}
	var input GoogleExchangeInput
	if err := c.ShouldBindJSON(&input); err != nil || !validLoginCodeFormat(input.Code) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": services.ErrInvalidGoogleLoginCode.Error()})
		return
	}
	access, refresh, err := ctrl.authSvc.ExchangeGoogleLoginCode(input.Code)
	if err != nil {
		respondAuthError(c, "GoogleExchange", err)
		return
	}
	setRefreshCookie(c, refresh)
	c.JSON(http.StatusOK, gin.H{
		"access_token": access,
	})
}

// validLoginCodeFormat memeriksa format kode yang diterbitkan
// backend: 64 karakter hex huruf kecil (32 byte acak).
func validLoginCodeFormat(code string) bool {
	if len(code) != 64 {
		return false
	}
	for _, ch := range code {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func (ctrl *AuthController) Refresh(c *gin.Context) {
	token, fromCookie := refreshTokenFromRequest(c)
	if token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Refresh token is required"})
		return
	}
	if fromCookie && !requireCookieCSRF(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Invalid request origin"})
		return
	}

	access, refresh, err := ctrl.authSvc.RefreshToken(token)
	if err != nil {
		respondAuthError(c, "Refresh", err)
		return
	}

	setRefreshCookie(c, refresh)
	c.JSON(http.StatusOK, gin.H{
		"access_token": access,
	})
}

func (ctrl *AuthController) Logout(c *gin.Context) {
	token, fromCookie := refreshTokenFromRequest(c)
	if fromCookie && !requireCookieCSRF(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Invalid request origin"})
		return
	}
	// No token at all: nothing to revoke, still clear the cookie.
	if token != "" {
		if err := ctrl.authSvc.Logout(token); err != nil {
			respondAuthError(c, "Logout", err)
			return
		}
	}

	clearRefreshCookie(c)
	c.JSON(http.StatusOK, gin.H{"message": "Logged out successfully"})
}
