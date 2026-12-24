package models

import "time"

// GoogleLoginCode adalah kode sekali pakai yang menjembatani redirect
// callback Google ke frontend. Hanya hash SHA-256 kode yang disimpan
// (seperti refresh token), jadi kebocoran DB tidak memberi kode yang
// bisa ditukar menjadi sesi. Kode mentah hanya muncul sekali di URL
// redirect ?code=... dan berumur sangat pendek (lihat services).
type GoogleLoginCode struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	CodeHash  string    `gorm:"type:varchar(64);unique;not null" json:"-"`
	UserID    uint      `gorm:"not null" json:"user_id"`
	User      User      `gorm:"foreignKey:UserID;constraint:OnDelete:CASCADE;" json:"-"`
	ExpiresAt time.Time `gorm:"not null" json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}
