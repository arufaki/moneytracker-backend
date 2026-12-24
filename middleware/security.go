package middleware

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// CORS allows the MoneyTracker frontend to call the API from the browser.
// Allowed: production frontend, Vercel preview deployments, local Vite dev,
// plus FRONTEND_URL from env when set. Credentials allowed: the refresh
// token travels in an HttpOnly cookie, so the browser needs
// Access-Control-Allow-Credentials with a specific (never '*') origin.
func CORS() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.Request.Header.Get("Origin")
		if AllowedOrigin(origin) {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Vary", "Origin")
		}
		if c.Request.Method == http.MethodOptions {
			if AllowedOrigin(origin) {
				c.Header("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
				c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization, Accept, X-Requested-With")
				c.Header("Access-Control-Max-Age", "86400")
			}
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func AllowedOrigin(origin string) bool {
	if origin == "https://moneytracker-frontend-five.vercel.app" || origin == "http://localhost:5173" {
		return true
	}
	// Vercel preview deployments of this project only. The team slug
	// suffix matters: anyone can deploy a project named
	// "moneytracker-frontend-*" under their own Vercel account and get a
	// matching *.vercel.app origin, so a bare prefix+suffix check would
	// hand credentialed CORS to attacker-controlled sites. A preview
	// outside this pattern can still be allowed exactly via FRONTEND_URL.
	if strings.HasPrefix(origin, "https://moneytracker-frontend-") &&
		strings.HasSuffix(origin, "-alfakih-anggi-s-projects.vercel.app") {
		return true
	}
	if frontendURL := os.Getenv("FRONTEND_URL"); frontendURL != "" && origin == frontendURL {
		return true
	}
	return false
}

// MaxBodySize limits the request body size.
func MaxBodySize(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

// SecurityHeaders sets defensive response headers on every response.
// The API serves JSON only, so a deny-all CSP is safe everywhere except
// the Swagger UI (which needs its own scripts/styles); nosniff stops
// browsers from reinterpreting JSON user data (names, descriptions) as
// HTML. Auth/profile responses carry tokens or personal data and must
// never be stored by caches, hence no-store on /auth/ and /api/.
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if !strings.HasPrefix(c.Request.URL.Path, "/swagger") {
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		}
		if strings.HasPrefix(c.Request.URL.Path, "/auth/") || strings.HasPrefix(c.Request.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		c.Next()
	}
}

type clientLimiter struct {
	count     int
	lastReset time.Time
}

// rateLimiterBy is the shared fixed-window limiter. keyOf decides the
// bucket (IP, user ID, ...). State is in-memory per process: on Vercel
// each warm instance counts separately, so limits are approximate
// there; they still blunt single-source abuse and cost spikes.
func rateLimiterBy(limit int, window time.Duration, keyOf func(*gin.Context) string) gin.HandlerFunc {
	var mu sync.Mutex
	clients := make(map[string]*clientLimiter)

	return func(c *gin.Context) {
		key := keyOf(c)
		now := time.Now()

		mu.Lock()
		// Bound memory: sweep expired buckets once the map grows, so a
		// flood of distinct IPs/users cannot grow it without limit.
		if len(clients) > 4096 {
			for k, cli := range clients {
				if now.Sub(cli.lastReset) > window {
					delete(clients, k)
				}
			}
		}
		cli, exists := clients[key]
		if !exists || now.Sub(cli.lastReset) > window {
			clients[key] = &clientLimiter{count: 1, lastReset: now}
			mu.Unlock()
			c.Next()
			return
		}

		if cli.count >= limit {
			retryAfter := int(window.Seconds() - now.Sub(cli.lastReset).Seconds())
			if retryAfter < 1 {
				retryAfter = 1
			}
			mu.Unlock()
			log.Printf("[SECURITY] Rate limit exceeded for %s on path: %s", key, c.Request.URL.Path)
			c.Header("Retry-After", fmt.Sprintf("%d", retryAfter))
			c.JSON(http.StatusTooManyRequests, gin.H{
				"success": false,
				"error":   "Too many requests, please try again later",
			})
			c.Abort()
			return
		}

		cli.count++
		mu.Unlock()
		c.Next()
	}
}

// RateLimiter limits requests per IP for a given window duration.
// Use for unauthenticated endpoints (login/register/refresh).
func RateLimiter(limit int, window time.Duration) gin.HandlerFunc {
	return rateLimiterBy(limit, window, func(c *gin.Context) string {
		return "ip:" + clientIP(c)
	})
}

// UserRateLimiter limits requests per authenticated user (from the JWT
// userID set by JWTAuth), falling back to IP when unauthenticated.
// Per-user buckets cannot be evaded by rotating IPs and do not punish
// unrelated users behind one NAT. Must run after JWTAuth.
func UserRateLimiter(limit int, window time.Duration) gin.HandlerFunc {
	return rateLimiterBy(limit, window, func(c *gin.Context) string {
		if userID, ok := c.Get("userID"); ok {
			if id, ok := userID.(uint); ok && id > 0 {
				return fmt.Sprintf("user:%d", id)
			}
		}
		return "ip:" + clientIP(c)
	})
}

// clientIP resolves the caller IP for rate limiting. Gin's default
// trusts every proxy, so c.ClientIP() takes the leftmost
// X-Forwarded-For entry — a value the caller can spoof to rotate
// rate-limit buckets. On Vercel the edge sets X-Vercel-Forwarded-For /
// X-Real-IP itself (overwriting caller-supplied values), so prefer
// those there; elsewhere fall back to Gin's resolution.
func clientIP(c *gin.Context) string {
	if os.Getenv("VERCEL") != "" {
		for _, header := range []string{"X-Vercel-Forwarded-For", "X-Real-IP"} {
			value := c.GetHeader(header)
			if i := strings.IndexByte(value, ','); i >= 0 {
				value = value[:i]
			}
			if ip := net.ParseIP(strings.TrimSpace(value)); ip != nil {
				return ip.String()
			}
		}
	}
	return c.ClientIP()
}

// LoginAttemptLimiter limits login attempts per (email, IP) pair on top
// of the per-IP limit, so credential stuffing against one account from
// one source is throttled sooner, while an attacker cannot lock a
// victim out from a different network. The body is read (bounded) and
// restored for the handler.
func LoginAttemptLimiter(limit int, window time.Duration) gin.HandlerFunc {
	limiter := rateLimiterBy(limit, window, func(c *gin.Context) string {
		email := ""
		if v, ok := c.Get("loginEmail"); ok {
			email, _ = v.(string)
		}
		return "login:" + email + "|" + clientIP(c)
	})
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			body, err := io.ReadAll(io.LimitReader(c.Request.Body, 4096))
			if err == nil {
				c.Request.Body = io.NopCloser(bytes.NewReader(body))
				var payload struct {
					Email string `json:"email"`
				}
				if json.Unmarshal(body, &payload) == nil {
					c.Set("loginEmail", strings.ToLower(strings.TrimSpace(payload.Email)))
				}
			}
		}
		limiter(c)
	}
}
