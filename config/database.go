package config

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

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
		// On Vercel many warm instances share one Neon database, so a
		// large per-instance pool multiplies into connection exhaustion.
		if os.Getenv("VERCEL") != "" {
			sqlDB.SetMaxOpenConns(5)
			sqlDB.SetMaxIdleConns(2)
		} else {
			sqlDB.SetMaxOpenConns(25)
			sqlDB.SetMaxIdleConns(5)
		}
		sqlDB.SetConnMaxLifetime(5 * time.Minute)
		sqlDB.SetConnMaxIdleTime(time.Minute)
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

// avatarColumnDDL adalah satu-satunya DDL yang dijalankan di setiap
// startup, termasuk cold start Vercel. models.User punya kolom
// avatar_url dan GORM memilihnya di query auth (login/refresh/profile),
// jadi tanpa kolom ini login langsung rusak setelah deploy. AutoMigrate
// penuh tidak aman di cold start (lihat ShouldRunMigration), sedangkan
// satu ALTER ... IF NOT EXISTS adalah satu round-trip: no-op cepat bila
// kolom sudah ada, dan menambah kolom (text NOT NULL DEFAULT ”) bila
// belum. Baris lama otomatis terisi ” oleh default.
const avatarColumnDDL = "ALTER TABLE users ADD COLUMN IF NOT EXISTS avatar_url text NOT NULL DEFAULT ''"

// EnsureAvatarColumn menjalankan avatarColumnDDL dengan timeout supaya
// cold start tidak menggantung tanpa batas. Pemanggil harus gagal keras
// (log.Fatal) bila ini error: melayani request tanpa kolom avatar_url
// hanya menghasilkan error login yang membingungkan di setiap request,
// sedangkan gagal di startup membuat deploy yang rusak terlihat jelas
// dan cold start berikutnya mencoba lagi.
func EnsureAvatarColumn(db *gorm.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return ensureAvatarColumn(func(query string) error {
		return db.WithContext(ctx).Exec(query).Error
	})
}

// ensureAvatarColumn dipisah dari GORM agar bisa dites tanpa database.
func ensureAvatarColumn(exec func(query string) error) error {
	if err := exec(avatarColumnDDL); err != nil {
		return fmt.Errorf("ensure users.avatar_url column: %w", err)
	}
	return nil
}

// currencyColumnDDL dan languageColumnDDL mengikuti pola
// avatarColumnDDL: kolom users.currency (mata uang tampilan, default
// IDR) dan users.language (bahasa tampilan, default id) dipilih GORM
// di query auth/profile, jadi keduanya wajib ada sebelum request
// pertama termasuk cold start Vercel. Baris lama terisi default.
const currencyColumnDDL = "ALTER TABLE users ADD COLUMN IF NOT EXISTS currency varchar(3) NOT NULL DEFAULT 'IDR'"
const languageColumnDDL = "ALTER TABLE users ADD COLUMN IF NOT EXISTS language varchar(2) NOT NULL DEFAULT 'id'"

// EnsureCurrencyColumn / EnsureLanguageColumn menjalankan DDL di atas
// dengan timeout; pemanggil harus gagal keras (log.Fatal) bila error,
// sama seperti EnsureAvatarColumn.
func EnsureCurrencyColumn(db *gorm.DB) error {
	return ensureUserColumn(db, currencyColumnDDL, "users.currency")
}

func EnsureLanguageColumn(db *gorm.DB) error {
	return ensureUserColumn(db, languageColumnDDL, "users.language")
}

func ensureUserColumn(db *gorm.DB, ddl, label string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return ensureColumn(func(query string) error {
		return db.WithContext(ctx).Exec(query).Error
	}, ddl, label)
}

// ensureColumn dipisah dari GORM agar bisa dites tanpa database.
func ensureColumn(exec func(query string) error, ddl, label string) error {
	if err := exec(ddl); err != nil {
		return fmt.Errorf("ensure %s column: %w", label, err)
	}
	return nil
}

// googleLoginCodesTableDDL membuat tabel kode login Google sekali
// pakai. Sama seperti avatarColumnDDL, ini dijalankan di setiap
// startup termasuk cold start Vercel (AutoMigrate penuh dilewati di
// sana): tanpa tabel ini callback Google gagal menyimpan kode dan
// login Google rusak setelah deploy. CREATE TABLE IF NOT EXISTS
// adalah satu round-trip dan no-op bila tabel sudah ada. Definisi
// kolom mengikuti models.GoogleLoginCode; constraint FK dinamai
// seperti konvensi GORM supaya AutoMigrate lokal tidak menambah FK
// duplikat.
const googleLoginCodesTableDDL = "CREATE TABLE IF NOT EXISTS google_login_codes (" +
	"id bigserial PRIMARY KEY, " +
	"code_hash varchar(64) NOT NULL UNIQUE, " +
	"user_id bigint NOT NULL, " +
	"expires_at timestamptz NOT NULL, " +
	"created_at timestamptz NOT NULL DEFAULT now(), " +
	"CONSTRAINT fk_google_login_codes_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)"

// EnsureGoogleLoginCodesTable menjalankan googleLoginCodesTableDDL
// dengan timeout supaya cold start tidak menggantung tanpa batas.
// Pemanggil harus gagal keras (log.Fatal) bila ini error, sama
// seperti EnsureAvatarColumn.
func EnsureGoogleLoginCodesTable(db *gorm.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return ensureGoogleLoginCodesTable(func(query string) error {
		return db.WithContext(ctx).Exec(query).Error
	})
}

// ensureGoogleLoginCodesTable dipisah dari GORM agar bisa dites
// tanpa database.
func ensureGoogleLoginCodesTable(exec func(query string) error) error {
	if err := exec(googleLoginCodesTableDDL); err != nil {
		return fmt.Errorf("ensure google_login_codes table: %w", err)
	}
	return nil
}

// MigrateAndSeed menjalankan auto-migration dan seeding data default
func MigrateAndSeed(db *gorm.DB) {
	// Auto-migrate semua model
	err := db.AutoMigrate(
		&models.User{},
		&models.EmailVerification{},
		&models.RefreshToken{},
		&models.GoogleLoginCode{},
		&models.Wallet{},
		&models.Category{},
		&models.Transaction{},
		&models.AILog{},
	)
	if err != nil {
		log.Fatal("Failed to migrate database:", err)
	}
	fmt.Println("Database migrated successfully")

	// AutoMigrate sudah menambah kolomnya; ensure idempoten ini menjaga
	// default currency/language tetap ada walau tabel dibuat jalur lain.
	if err := EnsureCurrencyColumn(db); err != nil {
		log.Fatal(err)
	}
	if err := EnsureLanguageColumn(db); err != nil {
		log.Fatal(err)
	}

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
