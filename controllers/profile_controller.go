package controllers

import (
	"errors"
	"io"
	"log"
	"net/http"

	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Overhead multipart (boundary + header part) di atas batas file 2 MiB.
const maxAvatarRequestBytes = services.MaxAvatarBytes + 64<<10

type ProfileController struct {
	service services.ProfileService
}

func NewProfileController(service services.ProfileService) *ProfileController {
	return &ProfileController{service: service}
}

func (ctrl *ProfileController) GetProfile(c *gin.Context) {
	userID := c.MustGet("userID").(uint)
	profile, err := ctrl.service.GetProfile(userID)
	if err != nil {
		respondProfileError(c, "GetProfile", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": profile})
}

// UpdateProfile menerima patch parsial name/currency/language
// (salah satu atau kombinasi). Field email (dan field lain) yang
// dikirim klien diabaikan, tidak pernah mengubah email.
func (ctrl *ProfileController) UpdateProfile(c *gin.Context) {
	userID := c.MustGet("userID").(uint)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var body struct {
		Name     *string `json:"name"`
		Currency *string `json:"currency"`
		Language *string `json:"language"`
	}
	if err := c.ShouldBindJSON(&body); err != nil ||
		(body.Name == nil && body.Currency == nil && body.Language == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "nama, mata uang, atau bahasa wajib diisi"})
		return
	}
	profile, err := ctrl.service.UpdateProfile(userID, body.Name, body.Currency, body.Language)
	if err != nil {
		respondProfileError(c, "UpdateProfile", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": profile})
}

func (ctrl *ProfileController) UploadAvatar(c *gin.Context) {
	userID := c.MustGet("userID").(uint)

	// Batas body keseluruhan sebelum parsing multipart.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAvatarRequestBytes)

	file, err := c.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": services.ErrAvatarTooLarge.Error()})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "file foto wajib diunggah dengan field 'file'"})
		return
	}
	if file.Size > services.MaxAvatarBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": services.ErrAvatarTooLarge.Error()})
		return
	}

	f, err := file.Open()
	if err != nil {
		log.Printf("[ERROR] UploadAvatar open: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	defer f.Close()

	// Baca dengan batas keras; jangan percaya file.Size saja.
	data, err := io.ReadAll(io.LimitReader(f, services.MaxAvatarBytes+1))
	if err != nil {
		log.Printf("[ERROR] UploadAvatar read: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	if int64(len(data)) > services.MaxAvatarBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": services.ErrAvatarTooLarge.Error()})
		return
	}

	profile, err := ctrl.service.UploadAvatar(c.Request.Context(), userID, data)
	if err != nil {
		respondProfileError(c, "UploadAvatar", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": profile})
}

func (ctrl *ProfileController) DeleteAvatar(c *gin.Context) {
	userID := c.MustGet("userID").(uint)
	profile, err := ctrl.service.DeleteAvatar(c.Request.Context(), userID)
	if err != nil {
		respondProfileError(c, "DeleteAvatar", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": profile})
}

func respondProfileError(c *gin.Context, op string, err error) {
	switch {
	case errors.Is(err, services.ErrInvalidName),
		errors.Is(err, services.ErrInvalidCurrency),
		errors.Is(err, services.ErrInvalidLanguage),
		errors.Is(err, services.ErrAvatarInvalidType),
		errors.Is(err, services.ErrAvatarTooManyPx):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrAvatarTooLarge):
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": err.Error()})
	case errors.Is(err, services.ErrStorageNotConfigured):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "penyimpanan foto belum dikonfigurasi"})
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "profil tidak ditemukan"})
	default:
		// Detail error (termasuk dari R2) hanya ke log server.
		log.Printf("[ERROR] %s: %v", op, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
	}
}
