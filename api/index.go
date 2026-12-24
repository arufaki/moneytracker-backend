package handler

import (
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
	app.Use(gin.Recovery())
	app.Use(middleware.CORS())

	config.ConnectDatabase()
	if config.ShouldRunMigration() {
		config.MigrateAndSeed(config.DB)
	}

	userRepo := repositories.NewUserRepository(config.DB)
	emailVerifRepo := repositories.NewEmailVerificationRepository(config.DB)
	refreshRepo := repositories.NewRefreshTokenRepository(config.DB)
	walletRepo := repositories.NewWalletRepository(config.DB)
	categoryRepo := repositories.NewCategoryRepository(config.DB)

	// Services
	emailSvc := services.NewEmailService()
	oauthSvc := services.NewOAuthService()
	authSvc := services.NewAuthService(userRepo, emailVerifRepo, refreshRepo, emailSvc, oauthSvc)
	walletSvc := services.NewWalletService(walletRepo)
	categorySvc := services.NewCategoryService(categoryRepo)

	aiLogRepo := repositories.NewAILogRepository(config.DB)
	aiSvc := services.NewAIService(aiLogRepo)

	transactionSvc := services.NewTransactionService(aiSvc, walletRepo, categoryRepo, config.DB)
	analyticsSvc := services.NewAnalyticsService(config.DB)

	rootCtrl := controllers.NewRootController()
	authCtrl := controllers.NewAuthController(authSvc, oauthSvc)
	walletCtrl := controllers.NewWalletController(walletSvc)
	categoryCtrl := controllers.NewCategoryController(categorySvc)
	chatCtrl := controllers.NewChatController(transactionSvc)
	analyticsCtrl := controllers.NewAnalyticsController(analyticsSvc)
	transactionCtrl := controllers.NewTransactionController(transactionSvc)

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
	})
}

func Handler(w http.ResponseWriter, r *http.Request) {
	once.Do(func() {
		initApp()
	})
	app.ServeHTTP(w, r)
}
