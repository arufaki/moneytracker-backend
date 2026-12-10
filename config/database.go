package config

import (
	"fmt"
	"log"
	"os"

	"money-tracker-ai/models"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

var DB *gorm.DB

func ConnectDatabase() {

	var dsn string

	databaseURL := os.Getenv("DATABASE_URL")

	if databaseURL != "" {
		dsn = databaseURL 
	} else {
		sslmode := os.Getenv("DB_SSLMODE")
		if sslmode == "" {
			sslmode = "disable"
		}

			dsn = fmt.Sprintf(
			"host=%s user=%s password=%s dbname=%s port=%s sslmode=%s TimeZone=Asia/Jakarta",
			os.Getenv("DB_HOST"),
			os.Getenv("DB_USER"),
			os.Getenv("DB_PASSWORD"),
			os.Getenv("DB_NAME"),
			os.Getenv("DB_PORT"),
			sslmode,
		)
	}


	database, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatal("Failed to connect to database!", err)
	}

	sqlDB, err := database.DB()
	if err == nil {
		sqlDB.SetMaxOpenConns(25)
		sqlDB.SetMaxIdleConns(5)
	}

	fmt.Println("Database connection successfully opened")
	DB = database
}

// ShouldRunMigration reports whether auto-migration should run on startup.
//
// On Vercel, every cold start re-runs the full AutoMigrate before serving any
// request. When Neon is asleep (free tier auto-suspends after idle), the
// dozens of information_schema queries take longer than the Hobby 10s
// function limit and Vercel kills the function (500 FUNCTION_INVOCATION_FAILED).
// Tables already exist in production, so migration is skipped on Vercel
// unless explicitly requested with RUN_MIGRATION=true.
// Local runs keep the old behavior: migration runs by default.
func ShouldRunMigration() bool {
	if os.Getenv("RUN_MIGRATION") == "true" {
		return true
	}
	if os.Getenv("RUN_MIGRATION") == "false" {
		return false
	}
	// Vercel sets VERCEL=1 automatically.
	return os.Getenv("VERCEL") == ""
}

// MigrateAndSeed menjalankan auto-migration dan seeding data default
func MigrateAndSeed(db *gorm.DB) {
	// Fresh migration (Issue #37): drop all tables except users, then recreate
	// via AutoMigrate below. One-shot, gated by FRESH_MIGRATION=true; only
	// runs when migration itself runs (RUN_MIGRATION=true on Vercel).
	if os.Getenv("FRESH_MIGRATION") == "true" {
		// Children first: transactions reference wallets and categories.
		for _, model := range []interface{}{
			&models.Transaction{},
			&models.AILog{},
			&models.EmailVerification{},
			&models.RefreshToken{},
			&models.Wallet{},
			&models.Category{},
		} {
			if err := db.Migrator().DropTable(model); err != nil {
				log.Fatal("Failed to drop table:", err)
			}
		}
		fmt.Println("Fresh migration: tables dropped")
	}

	// Auto-migrate semua model
	err := db.AutoMigrate(
		&models.User{},
		&models.EmailVerification{},
		&models.RefreshToken{},
		&models.Wallet{},
		&models.Category{},
		&models.Transaction{},
		&models.AILog{},
	)
	if err != nil {
		log.Fatal("Failed to migrate database:", err)
	}
	fmt.Println("Database migrated successfully")

	// Seed Categories default jika tabel masih kosong
	var categoryCount int64
	db.Model(&models.Category{}).Count(&categoryCount)
	if categoryCount == 0 {
		defaultCategories := []models.Category{
			{Name: "Makanan", Type: "expense"},
			{Name: "Transportasi", Type: "expense"},
			{Name: "Gaji", Type: "income"},
			{Name: "Hiburan", Type: "expense"},
			{Name: "Belanja", Type: "expense"},
			{Name: "Tagihan", Type: "expense"},
		}
		db.Create(&defaultCategories)
		fmt.Println("Categories seeded successfully")
	}
}
