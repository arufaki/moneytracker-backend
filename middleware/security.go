package middleware

import (
	"log"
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
				c.Header("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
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
	// shortcut: Vercel preview deployments share this prefix; tighten if a custom domain is added.
	if strings.HasPrefix(origin, "https://moneytracker-frontend-") && strings.HasSuffix(origin, ".vercel.app") {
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

type clientLimiter struct {
	count     int
	lastReset time.Time
}

// RateLimiter limits requests per IP for a given window duration.
func RateLimiter(limit int, window time.Duration) gin.HandlerFunc {
	var mu sync.Mutex
	clients := make(map[string]*clientLimiter)

	return func(c *gin.Context) {
		ip := c.ClientIP()
		now := time.Now()

		mu.Lock()
		cli, exists := clients[ip]
		if !exists || now.Sub(cli.lastReset) > window {
			clients[ip] = &clientLimiter{count: 1, lastReset: now}
			mu.Unlock()
			c.Next()
			return
		}

		if cli.count >= limit {
			mu.Unlock()
			log.Printf("[SECURITY] Rate limit exceeded for IP: %s on path: %s", ip, c.Request.URL.Path)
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
