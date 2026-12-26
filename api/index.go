package handler

import (
	"log"
	"net/http"
	"sync"

	"money-tracker-ai/config"
	"money-tracker-ai/controllers"
	_ "money-tracker-ai/docs"
	"money-tracker-ai/middleware"
	"money-tracker-ai/repositories"
	"money-tracker-ai/routes"
	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

var (
	app  *gin.Engine
	once sync.Once
)

func initApp() {
	gin.SetMode(gin.ReleaseMode)
	app = gin.New()
	// Do not trust X-Forwarded-For from callers (Gin default trusts all
	// proxies, which is spoofable). Rate limiting reads the Vercel
	// edge-set headers instead; see middleware.clientIP.
	_ = app.SetTrustedProxies(nil)
	app.Use(gin.Recovery())
	app.Use(middleware.SecurityHeaders())
	app.Use(middleware.CORS())
	app.Use(middleware.MaxBodySize(3 * 1024 * 1024)) // sama dengan main.go: avatar maks 2MB + overhead multipart

	config.ConnectDatabase()
	// Kolom avatar_url wajib ada sebelum request pertama, termasuk saat
	// AutoMigrate dilewati di Vercel; satu ALTER idempoten (lihat config).
	if err := config.EnsureAvatarColumn(config.DB); err != nil {
		log.Fatal(err)
	}
	// Tabel kode login Google sekali pakai wajib ada sebelum request
	// pertama, termasuk saat AutoMigrate dilewati di Vercel.
	if err := config.EnsureGoogleLoginCodesTable(config.DB); err != nil {
		log.Fatal(err)
	}
	// Kolom currency/language wajib ada sebelum request pertama,
	// termasuk saat AutoMigrate dilewati di Vercel.
	if err := config.EnsureCurrencyColumn(config.DB); err != nil {
		log.Fatal(err)
	}
	if err := config.EnsureLanguageColumn(config.DB); err != nil {
		log.Fatal(err)
	}
	if config.ShouldRunMigration() {
		config.MigrateAndSeed(config.DB)
	}

	userRepo := repositories.NewUserRepository(config.DB)
	emailVerifRepo := repositories.NewEmailVerificationRepository(config.DB)
	refreshRepo := repositories.NewRefreshTokenRepository(config.DB)
	googleCodeRepo := repositories.NewGoogleLoginCodeRepository(config.DB)
	walletRepo := repositories.NewWalletRepository(config.DB)
	categoryRepo := repositories.NewCategoryRepository(config.DB)

	// Services
	emailSvc := services.NewEmailService()
	oauthSvc := services.NewOAuthService()
	authSvc := services.NewAuthService(userRepo, emailVerifRepo, refreshRepo, googleCodeRepo, emailSvc, oauthSvc)
	walletSvc := services.NewWalletService(walletRepo)
	categorySvc := services.NewCategoryService(categoryRepo)

	aiLogRepo := repositories.NewAILogRepository(config.DB)
	aiSvc := services.NewAIService(aiLogRepo)

	transactionSvc := services.NewTransactionService(aiSvc, walletRepo, categoryRepo, config.DB)
	analyticsSvc := services.NewAnalyticsService(config.DB)
	profileSvc := services.NewProfileService(userRepo, services.NewR2Store(services.R2ConfigFromEnv()))

	rootCtrl := controllers.NewRootController()
	authCtrl := controllers.NewAuthController(authSvc, oauthSvc)
	walletCtrl := controllers.NewWalletController(walletSvc)
	categoryCtrl := controllers.NewCategoryController(categorySvc)
	chatCtrl := controllers.NewChatController(transactionSvc)
	analyticsCtrl := controllers.NewAnalyticsController(analyticsSvc)
	transactionCtrl := controllers.NewTransactionController(transactionSvc)
	profileCtrl := controllers.NewProfileController(profileSvc)
	currencyCtrl := controllers.NewCurrencyController(services.NewCurrencyService())

	// Swagger UI route
	app.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))

	// Healthcheck endpoint
	app.GET("/ping", func(c *gin.Context) {
		dbStatus := "connected"
		if config.DB != nil {
			sqlDB, err := config.DB.DB()
			if err != nil || sqlDB.Ping() != nil {
				dbStatus = "disconnected"
			}
		} else {
			dbStatus = "disconnected"
		}

		c.JSON(http.StatusOK, gin.H{
			"status":    "ok",
			"db_status": dbStatus,
		})
	})

	routes.SetupRoutes(app, routes.RouterConfig{
		RootController:        rootCtrl,
		AuthController:        authCtrl,
		WalletController:      walletCtrl,
		CategoryController:    categoryCtrl,
		ChatController:        chatCtrl,
		AnalyticsController:   analyticsCtrl,
		TransactionController: transactionCtrl,
		ProfileController:     profileCtrl,
		CurrencyController:    currencyCtrl,
	})
}

func Handler(w http.ResponseWriter, r *http.Request) {
	once.Do(func() {
		initApp()
	})
	app.ServeHTTP(w, r)
}
