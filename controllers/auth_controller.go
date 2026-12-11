package controllers

import (
	"fmt"
	"net/http"
	"os"
	"strconv"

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

type RegisterInput struct {
	Email    string `json:"email" binding:"required,email"`
	Name     string `json:"name" binding:"required"`
	Password string `json:"password" binding:"required,min=6"`
}

type LoginInput struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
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

func (ctrl *AuthController) Register(c *gin.Context) {
	var input RegisterInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := ctrl.authSvc.Register(input.Email, input.Name, input.Password); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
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
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Email verified successfully. You can now login."})
}

func (ctrl *AuthController) Login(c *gin.Context) {
	var input LoginInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	access, refresh, err := ctrl.authSvc.Login(input.Email, input.Password)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}

	setRefreshCookie(c, refresh)
	c.JSON(http.StatusOK, gin.H{
		"access_token": access,
	})
}

func (ctrl *AuthController) GoogleRedirect(c *gin.Context) {
	url := ctrl.oauthSvc.GetAuthURL("state-token")
	c.Redirect(http.StatusTemporaryRedirect, url)
}

func (ctrl *AuthController) GoogleCallback(c *gin.Context) {
	code := c.Query("code")
	if code == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Code query parameter missing"})
		return
	}

	access, refresh, err := ctrl.authSvc.GoogleLogin(code)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	frontendURL := os.Getenv("FRONTEND_URL")
	if frontendURL == "" {
		frontendURL = "http://localhost:3000"
	}

	setRefreshCookie(c, refresh)
	redirectTarget := fmt.Sprintf("%s/auth/callback?access_token=%s", frontendURL, access)
	c.Redirect(http.StatusTemporaryRedirect, redirectTarget)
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
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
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
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	clearRefreshCookie(c)
	c.JSON(http.StatusOK, gin.H{"message": "Logged out successfully"})
}
