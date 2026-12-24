package repositories

import (
	"time"

	"money-tracker-ai/models"

	"gorm.io/gorm"
)

type GoogleLoginCodeRepository interface {
	Create(code *models.GoogleLoginCode) error
	// Consume menukar hash kode menjadi user_id secara atomik: baris
	// hanya terhapus (dan user_id dikembalikan) bila kode ada dan
	// belum kedaluwarsa. Kode salah, kedaluwarsa, atau yang sudah
	// dipakai semuanya menghasilkan gorm.ErrRecordNotFound, sehingga
	// pemanggil tidak bisa membedakannya dan replay/race selalu gagal
	// untuk pemenang kedua.
	Consume(codeHash string, now time.Time) (uint, error)
	DeleteExpired(now time.Time) error
}

type googleLoginCodeRepository struct {
	db *gorm.DB
}

func NewGoogleLoginCodeRepository(db *gorm.DB) GoogleLoginCodeRepository {
	return &googleLoginCodeRepository{db: db}
}

func (r *googleLoginCodeRepository) Create(code *models.GoogleLoginCode) error {
	return r.db.Create(code).Error
}

func (r *googleLoginCodeRepository) Consume(codeHash string, now time.Time) (uint, error) {
	var row struct {
		UserID uint
	}
	// Satu operasi DELETE ... RETURNING: tidak ada jendela
	// check-then-delete tempat dua request bersamaan sama-sama lolos.
	err := r.db.Raw(
		"DELETE FROM google_login_codes WHERE code_hash = ? AND expires_at > ? RETURNING user_id",
		codeHash, now,
	).Scan(&row).Error
	if err != nil {
		return 0, err
	}
	if row.UserID == 0 {
		return 0, gorm.ErrRecordNotFound
	}
	return row.UserID, nil
}

func (r *googleLoginCodeRepository) DeleteExpired(now time.Time) error {
	return r.db.Where("expires_at <= ?", now).Delete(&models.GoogleLoginCode{}).Error
}
