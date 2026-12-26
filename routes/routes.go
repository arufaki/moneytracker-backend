package routes

import (
	"time"

	"money-tracker-ai/controllers"
	"money-tracker-ai/middleware"

	"github.com/gin-gonic/gin"
)

type RouterConfig struct {
	RootController        *controllers.RootController
	AuthController        *controllers.AuthController
	WalletController      *controllers.WalletController
	CategoryController    *controllers.CategoryController
	ChatController        *controllers.ChatController
	AnalyticsController   *controllers.AnalyticsController
	TransactionController *controllers.TransactionController
	ProfileController     *controllers.ProfileController
	CurrencyController    *controllers.CurrencyController
}

func SetupRoutes(r *gin.Engine, cfg RouterConfig) {
	r.GET("/", cfg.RootController.GetAPIDocumentation)

	// Public Auth routes
	auth := r.Group("/auth")
	{
		// Unauthenticated endpoints are rate limited per IP (plus per
		// email+IP for login). Limits stay generous because requests
		// arrive through the frontend proxy, so the visible IP may be
		// shared by many users; bcrypt cost and the per-email login
		// limit carry the anti-stuffing weight. (In-memory per
		// instance; see middleware.)
		auth.POST("/register", middleware.RateLimiter(30, time.Hour), cfg.AuthController.Register)
		auth.GET("/verify", middleware.RateLimiter(60, 5*time.Minute), cfg.AuthController.VerifyEmail)
		auth.POST("/login", middleware.RateLimiter(60, 5*time.Minute), middleware.LoginAttemptLimiter(10, 5*time.Minute), cfg.AuthController.Login)
		auth.POST("/refresh", middleware.RateLimiter(120, 5*time.Minute), cfg.AuthController.Refresh)
		auth.GET("/google", cfg.AuthController.GoogleRedirect)
		auth.GET("/google/callback", cfg.AuthController.GoogleCallback)
		// Penukaran kode sekali pakai menjadi sesi: sekali per login
		// Google yang sah, jadi limitnya jauh lebih ketat dari refresh.
		auth.POST("/google/exchange", middleware.RateLimiter(20, 5*time.Minute), cfg.AuthController.GoogleExchange)

		// Protected Auth route
		auth.POST("/logout", middleware.JWTAuth(), cfg.AuthController.Logout)
	}

	// Protected API routes
	api := r.Group("/api", middleware.JWTAuth())
	{
		// Wallet routes
		wallets := api.Group("/wallets")
		{
			wallets.GET("", cfg.WalletController.GetAllWallets)
			wallets.GET("/:id", cfg.WalletController.GetWalletByID)
			wallets.POST("", cfg.WalletController.CreateWallet)
		}

		// Category routes
		categories := api.Group("/categories")
		{
			categories.GET("", cfg.CategoryController.GetAllCategories)
			categories.GET("/:id", cfg.CategoryController.GetCategoryByID)
			categories.POST("", cfg.CategoryController.CreateCategory)
			categories.DELETE("/:id", cfg.CategoryController.DeleteCategory)
		}

		// Chat route (AI-powered transaction with rate limit & 4KB body limit)
		api.POST("/chat", middleware.UserRateLimiter(10, time.Minute), middleware.MaxBodySize(4096), cfg.ChatController.Chat)

		// Analytics route
		api.GET("/summary", cfg.AnalyticsController.GetSummary)

		// Profile routes
		api.GET("/profile", cfg.ProfileController.GetProfile)
		api.PATCH("/profile", cfg.ProfileController.UpdateProfile)
		// Avatar upload is the expensive endpoint (decode + R2 write):
		// 10 per 10 minutes per user is far above normal profile edits
		// and E2E retries, but caps storage/egress abuse per account.
		api.POST("/profile/avatar", middleware.UserRateLimiter(10, 10*time.Minute), cfg.ProfileController.UploadAvatar)
		api.DELETE("/profile/avatar", cfg.ProfileController.DeleteAvatar)

		// Display-currency rate (IDR -> ?to=USD), cached server-side;
		// per-user limit caps upstream abuse on cold caches.
		api.GET("/currency/rate", middleware.UserRateLimiter(60, time.Minute), cfg.CurrencyController.GetRate)

		// Transaction history routes
		api.GET("/transactions", cfg.TransactionController.ListTransactions)
		api.DELETE("/transactions/:id", cfg.TransactionController.DeleteTransaction)
	}
}
