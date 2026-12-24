package services

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"money-tracker-ai/config"
	"money-tracker-ai/models"
	"money-tracker-ai/repositories"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type AuthService interface {
	Register(email, name, password string) error
	VerifyEmail(token string) error
	Login(email, password string) (accessToken, refreshToken string, err error)
	GoogleLogin(code string) (accessToken, refreshToken string, err error)
	RefreshToken(refreshToken string) (newAccessToken, newRefreshToken string, err error)
	Logout(refreshToken string) error
}

// User-facing auth errors. Controllers return these messages as-is and
// map every other error to a generic 500, so internal details (DB,
// OAuth provider responses) never reach the client.
var (
	ErrEmailAlreadyRegistered   = errors.New("email is already registered")
	ErrInvalidCredentials       = errors.New("invalid email or password")
	ErrEmailNotVerified         = errors.New("account email is not verified")
	ErrUseGoogleLogin           = errors.New("please login with Google OAuth")
	ErrInvalidVerificationToken = errors.New("invalid or expired verification token")
	ErrVerificationTokenExpired = errors.New("verification token expired")
	ErrInvalidRefreshToken      = errors.New("invalid refresh token")
	ErrRefreshTokenExpired      = errors.New("refresh token expired")
	ErrGoogleEmailNotVerified   = errors.New("google account email is not verified")
	ErrNameEmpty                = errors.New("name cannot be empty")
)

type authService struct {
	userRepo       repositories.UserRepository
	emailVerifRepo repositories.EmailVerificationRepository
	refreshRepo    repositories.RefreshTokenRepository
	emailSvc       EmailService
	oauthSvc       OAuthService
}

func NewAuthService(
	userRepo repositories.UserRepository,
	emailVerifRepo repositories.EmailVerificationRepository,
	refreshRepo repositories.RefreshTokenRepository,
	emailSvc EmailService,
	oauthSvc OAuthService,
) AuthService {
	return &authService{
		userRepo:       userRepo,
		emailVerifRepo: emailVerifRepo,
		refreshRepo:    refreshRepo,
		emailSvc:       emailSvc,
		oauthSvc:       oauthSvc,
	}
}

func (s *authService) Register(email, name, password string) error {
	// Normalize so A@x.com and a@x.com cannot become two accounts
	// (the DB unique index is case-sensitive; lookups are not).
	email = strings.ToLower(strings.TrimSpace(email))
	name = sanitizeDisplayName(name)
	if name == "" {
		return ErrNameEmpty
	}
	existing, err := s.userRepo.FindByEmail(email)
	if err == nil && existing != nil {
		return ErrEmailAlreadyRegistered
	}

	hashedBytes, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}
	hashStr := string(hashedBytes)

	user := &models.User{
		Email:        email,
		Name:         name,
		PasswordHash: &hashStr,
		IsVerified:   false,
	}
	if err := s.userRepo.Create(user); err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return fmt.Errorf("failed to generate verification token: %w", err)
	}
	verifToken := hex.EncodeToString(tokenBytes)

	// Only the hash is stored, like refresh tokens: a DB leak must not
	// hand out usable verification links. The raw token goes by email.
	ev := &models.EmailVerification{
		UserID:    user.ID,
		Token:     hashToken(verifToken),
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := s.emailVerifRepo.Create(ev); err != nil {
		return fmt.Errorf("failed to create verification record: %w", err)
	}

	return s.emailSvc.SendVerificationEmail(user.Email, user.Name, verifToken)
}

func (s *authService) VerifyEmail(token string) error {
	ev, err := s.emailVerifRepo.FindByToken(hashToken(token))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrInvalidVerificationToken
		}
		return err
	}

	if time.Now().After(ev.ExpiresAt) {
		s.emailVerifRepo.DeleteByUserID(ev.UserID)
		return ErrVerificationTokenExpired
	}

	user, err := s.userRepo.FindByID(ev.UserID)
	if err != nil {
		return errors.New("user not found")
	}

	user.IsVerified = true
	if err := s.userRepo.Update(user); err != nil {
		return fmt.Errorf("failed to verify user: %w", err)
	}

	_ = s.emailVerifRepo.DeleteByUserID(ev.UserID)
	return nil
}

func (s *authService) Login(email, password string) (string, string, error) {
	user, err := s.userRepo.FindByEmail(strings.ToLower(strings.TrimSpace(email)))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Burn one bcrypt comparison so "email not registered"
			// takes as long as "wrong password" (timing enumeration).
			_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(password))
			return "", "", ErrInvalidCredentials
		}
		return "", "", err
	}

	if !user.IsVerified {
		return "", "", ErrEmailNotVerified
	}

	if user.PasswordHash == nil || *user.PasswordHash == "" {
		return "", "", ErrUseGoogleLogin
	}

	if err := bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(password)); err != nil {
		return "", "", ErrInvalidCredentials
	}

	return s.issueTokens(user.ID)
}

func (s *authService) GoogleLogin(code string) (string, string, error) {
	userInfo, err := s.oauthSvc.ExchangeCode(code)
	if err != nil {
		return "", "", fmt.Errorf("oauth exchange failed: %w", err)
	}
	// Linking by email is only safe when Google asserts the address is
	// verified; otherwise an unverified Google account carrying someone
	// else's email could take over their password account.
	userInfo.Email = strings.ToLower(strings.TrimSpace(userInfo.Email))
	userInfo.Name = sanitizeDisplayName(userInfo.Name)
	if userInfo.ID == "" || userInfo.Email == "" || !userInfo.EmailVerified {
		return "", "", ErrGoogleEmailNotVerified
	}

	var user *models.User
	userByGoogle, err := s.userRepo.FindByGoogleID(userInfo.ID)
	if err == nil && userByGoogle != nil {
		user = userByGoogle
	} else {
		userByEmail, err := s.userRepo.FindByEmail(userInfo.Email)
		if err == nil && userByEmail != nil {
			userByEmail.GoogleID = &userInfo.ID
			userByEmail.IsVerified = true
			if err := s.userRepo.Update(userByEmail); err != nil {
				return "", "", fmt.Errorf("failed to link Google ID: %w", err)
			}
			user = userByEmail
		} else {
			newUser := &models.User{
				Email:      userInfo.Email,
				Name:       userInfo.Name,
				GoogleID:   &userInfo.ID,
				IsVerified: true,
			}
			if err := s.userRepo.Create(newUser); err != nil {
				return "", "", fmt.Errorf("failed to create user via Google: %w", err)
			}
			user = newUser
		}
	}

	return s.issueTokens(user.ID)
}

// dummyPasswordHash is a cost-12 bcrypt hash of a throwaway password,
// used only to equalize login timing for unknown emails.
const dummyPasswordHash = "$2a$12$noDshynJJcy3R25Gz3Kipejik5dr43roLu2RbVrkxHdQc4eoR6xey"

// refreshGracePeriod: token lama tetap berlaku sekian lama setelah
// rotasi, supaya retry setelah respons hilang (timeout) atau refresh
// dari tab lain tidak langsung logout.
const refreshGracePeriod = 60 * time.Second

func (s *authService) RefreshToken(rawRefreshToken string) (string, string, error) {
	hashed := hashToken(rawRefreshToken)
	rt, err := s.refreshRepo.FindByToken(hashed)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", ErrInvalidRefreshToken
		}
		return "", "", err
	}

	if time.Now().After(rt.ExpiresAt) {
		_ = s.refreshRepo.DeleteByToken(hashed)
		return "", "", ErrRefreshTokenExpired
	}

	// Rotasi dengan grace period singkat: token lama tetap berlaku
	// 60 detik setelah rotasi, supaya retry setelah respons hilang
	// (timeout) atau refresh dari tab lain tidak langsung logout.
	// Hanya rotasi pertama yang memendekkan expiry; pemakaian ulang
	// dalam masa grace tidak memperpanjang jendela. Tanpa perubahan
	// skema: memakai kolom ExpiresAt yang sudah ada.
	if time.Until(rt.ExpiresAt) > 2*time.Minute {
		rt.ExpiresAt = time.Now().Add(refreshGracePeriod)
		_ = s.refreshRepo.Update(rt)
	}

	return s.issueTokens(rt.UserID)
}

func (s *authService) Logout(rawRefreshToken string) error {
	hashed := hashToken(rawRefreshToken)
	return s.refreshRepo.DeleteByToken(hashed)
}

func (s *authService) issueTokens(userID uint) (string, string, error) {
	accessToken, err := s.issueJWT(userID)
	if err != nil {
		return "", "", err
	}

	rawRefresh, hashedRefresh := generateRefreshTokenPair()
	expiryDays := 7
	if daysStr := os.Getenv("REFRESH_TOKEN_EXPIRY_DAYS"); daysStr != "" {
		if d, err := strconv.Atoi(daysStr); err == nil && d > 0 {
			expiryDays = d
		}
	}

	rt := &models.RefreshToken{
		UserID:    userID,
		Token:     hashedRefresh,
		ExpiresAt: time.Now().Add(time.Duration(expiryDays) * 24 * time.Hour),
	}
	if err := s.refreshRepo.Create(rt); err != nil {
		return "", "", fmt.Errorf("failed to store refresh token: %w", err)
	}

	return accessToken, rawRefresh, nil
}

func (s *authService) issueJWT(userID uint) (string, error) {
	jwtSecret, err := config.JWTSecret()
	if err != nil {
		// Fail closed, matching JWTAuth: never sign with a known secret.
		return "", err
	}

	expiryMinutes := 15
	if expStr := os.Getenv("JWT_EXPIRY_MINUTES"); expStr != "" {
		if m, err := strconv.Atoi(expStr); err == nil && m > 0 {
			expiryMinutes = m
		}
	}

	claims := jwt.MapClaims{
		"user_id": userID,
		"exp":     time.Now().Add(time.Duration(expiryMinutes) * time.Minute).Unix(),
		"iat":     time.Now().Unix(),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

func generateRefreshTokenPair() (string, string) {
	bytes := make([]byte, 32)
	rand.Read(bytes)
	raw := hex.EncodeToString(bytes)
	return raw, hashToken(raw)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
