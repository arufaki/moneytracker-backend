package models

import "time"

// ProfileResponse adalah bentuk profil yang aman dikembalikan ke frontend.
// Sengaja terpisah dari User agar field sensitif (password hash, google id)
// tidak pernah ikut terkirim.
type ProfileResponse struct {
	ID         uint      `json:"id"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	AvatarURL  string    `json:"avatar_url"`
	Currency   string    `json:"currency"`
	Language   string    `json:"language"`
	IsVerified bool      `json:"is_verified"`
	CreatedAt  time.Time `json:"created_at"`
}

func NewProfileResponse(u *User) *ProfileResponse {
	// Baris lama / kolom yang belum terisi: tampilkan default IDR.
	currency := u.Currency
	if currency == "" {
		currency = "IDR"
	}
	language := u.Language
	if language == "" {
		language = "id"
	}
	return &ProfileResponse{
		ID:         u.ID,
		Name:       u.Name,
		Email:      u.Email,
		AvatarURL:  u.AvatarURL,
		Currency:   currency,
		Language:   language,
		IsVerified: u.IsVerified,
		CreatedAt:  u.CreatedAt,
	}
}
