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
	IsVerified bool      `json:"is_verified"`
	CreatedAt  time.Time `json:"created_at"`
}

func NewProfileResponse(u *User) *ProfileResponse {
	return &ProfileResponse{
		ID:         u.ID,
		Name:       u.Name,
		Email:      u.Email,
		AvatarURL:  u.AvatarURL,
		IsVerified: u.IsVerified,
		CreatedAt:  u.CreatedAt,
	}
}
