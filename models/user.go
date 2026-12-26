package models

import "time"

type User struct {
	ID           uint    `gorm:"primaryKey" json:"id"`
	Email        string  `gorm:"type:varchar(191);unique;not null" json:"email"`
	Name         string  `gorm:"type:varchar(100);not null" json:"name"`
	PasswordHash *string `gorm:"type:varchar(255)" json:"-"`
	GoogleID     *string `gorm:"type:varchar(191);unique" json:"google_id,omitempty"`
	AvatarURL    string  `gorm:"type:text;not null;default:''" json:"avatar_url"`
	// Currency adalah mata uang TAMPILAN per user (whitelist di
	// services/currency.go). Data keuangan tetap IDR; nilai ini hanya
	// menentukan konversi saat ditampilkan.
	Currency string `gorm:"type:varchar(3);not null;default:'IDR'" json:"currency"`
	// Language adalah bahasa tampilan/jawaban chat per user: "id"
	// atau "en" (whitelist di services/i18n.go).
	Language   string    `gorm:"type:varchar(2);not null;default:'id'" json:"language"`
	IsVerified bool      `gorm:"default:false" json:"is_verified"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}
