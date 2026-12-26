package services

import (
	"context"
	"errors"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"

	"money-tracker-ai/models"
	"money-tracker-ai/repositories"
)

var ErrInvalidName = errors.New("nama harus 1-100 karakter")

type ProfileService interface {
	GetProfile(userID uint) (*models.ProfileResponse, error)
	// UpdateProfile menerapkan patch parsial: hanya field non-nil
	// yang diubah (name, currency, dan/atau language).
	UpdateProfile(userID uint, name, currency, language *string) (*models.ProfileResponse, error)
	// UploadAvatar memproses gambar mentah, mengunggah ke storage, lalu
	// menyimpan URL publiknya. Objek lama dihapus best-effort setelah
	// URL baru tersimpan di DB.
	UploadAvatar(ctx context.Context, userID uint, rawImage []byte) (*models.ProfileResponse, error)
	DeleteAvatar(ctx context.Context, userID uint) (*models.ProfileResponse, error)
}

type profileService struct {
	userRepo repositories.UserRepository
	store    AvatarStore
}

func NewProfileService(userRepo repositories.UserRepository, store AvatarStore) ProfileService {
	return &profileService{userRepo: userRepo, store: store}
}

// ValidateProfileName: trim, lalu 1-100 rune (bukan byte, supaya nama
// dengan karakter non-ASCII tidak terpotong hitungannya).
func ValidateProfileName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	// Control characters (newlines etc.) have no place in a display
	// name; they only serve log/prompt smuggling.
	if strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", ErrInvalidName
	}
	if n := utf8.RuneCountInString(trimmed); n < 1 || n > 100 {
		return "", ErrInvalidName
	}
	return trimmed, nil
}

func (s *profileService) GetProfile(userID uint) (*models.ProfileResponse, error) {
	user, err := s.userRepo.FindByID(userID)
	if err != nil {
		return nil, err
	}
	return models.NewProfileResponse(user), nil
}

func (s *profileService) UpdateProfile(userID uint, name, currency, language *string) (*models.ProfileResponse, error) {
	// Validasi semua field dulu: patch yang sebagian invalid tidak
	// boleh menyimpan sebagian lainnya. Hanya kolom name/currency/
	// language yang disentuh; email tidak pernah diubah di sini.
	fields := map[string]interface{}{}
	if name != nil {
		trimmed, err := ValidateProfileName(*name)
		if err != nil {
			return nil, err
		}
		fields["name"] = trimmed
	}
	if currency != nil {
		code, ok := NormalizeCurrency(*currency)
		if !ok {
			return nil, ErrInvalidCurrency
		}
		fields["currency"] = code
	}
	if language != nil {
		lang, ok := NormalizeLanguage(*language)
		if !ok {
			return nil, ErrInvalidLanguage
		}
		fields["language"] = lang
	}
	if len(fields) == 0 {
		return nil, ErrInvalidName
	}
	if err := s.userRepo.UpdateFields(userID, fields); err != nil {
		return nil, err
	}
	return s.GetProfile(userID)
}

func (s *profileService) UploadAvatar(ctx context.Context, userID uint, rawImage []byte) (*models.ProfileResponse, error) {
	user, err := s.userRepo.FindByID(userID)
	if err != nil {
		return nil, err
	}

	jpegData, err := ProcessAvatar(rawImage)
	if err != nil {
		return nil, err
	}

	// Upload dulu, DB kemudian: bila upload gagal (termasuk env R2 belum
	// lengkap -> ErrStorageNotConfigured), profil lama utuh.
	newURL, err := s.store.PutAvatar(ctx, userID, jpegData)
	if err != nil {
		return nil, err
	}

	if err := s.userRepo.UpdateFields(userID, map[string]interface{}{"avatar_url": newURL}); err != nil {
		// DB gagal: bersihkan objek baru agar tidak jadi yatim.
		if delErr := s.store.DeleteByPublicURL(ctx, newURL); delErr != nil {
			log.Printf("[WARN] gagal membersihkan avatar baru user %d: %v", userID, delErr)
		}
		return nil, err
	}

	// URL baru sudah tersimpan; hapus objek lama best-effort.
	if user.AvatarURL != "" && user.AvatarURL != newURL {
		if delErr := s.store.DeleteByPublicURL(ctx, user.AvatarURL); delErr != nil {
			log.Printf("[WARN] gagal menghapus avatar lama user %d: %v", userID, delErr)
		}
	}
	return s.GetProfile(userID)
}

func (s *profileService) DeleteAvatar(ctx context.Context, userID uint) (*models.ProfileResponse, error) {
	user, err := s.userRepo.FindByID(userID)
	if err != nil {
		return nil, err
	}
	if user.AvatarURL == "" {
		// Sudah kosong: sukses idempoten, termasuk saat R2 belum
		// terkonfigurasi.
		return models.NewProfileResponse(user), nil
	}

	oldURL := user.AvatarURL
	if err := s.userRepo.UpdateFields(userID, map[string]interface{}{"avatar_url": ""}); err != nil {
		return nil, err
	}
	// Best-effort: kegagalan hapus objek (atau R2 belum terkonfigurasi)
	// tidak menggagalkan penghapusan dari profil.
	if delErr := s.store.DeleteByPublicURL(ctx, oldURL); delErr != nil {
		log.Printf("[WARN] gagal menghapus objek avatar user %d: %v", userID, delErr)
	}
	return s.GetProfile(userID)
}
