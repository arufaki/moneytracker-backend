package services

import (
	"errors"
	"fmt"
	"money-tracker-ai/models"
	"money-tracker-ai/repositories"
	"sync"
)

type WalletService interface {
	GetAllWallets(userID uint) ([]models.Wallet, error)
	GetWalletByID(id uint, userID uint) (*models.Wallet, error)
	CreateWallet(userID uint, name string, initialBalance float64) (*models.Wallet, error)
	UpdateWalletBalance(id uint, userID uint, amount float64, transactionType string) error
}

// User-facing wallet errors; controllers map anything else to a
// generic 500 so DB errors do not leak.
var (
	ErrWalletNameEmpty       = errors.New("wallet name cannot be empty")
	ErrWalletBalanceNegative = errors.New("initial balance cannot be negative")
	ErrWalletAlreadyExists   = errors.New("wallet already exists")
	ErrWalletNotFound        = errors.New("wallet not found")
	ErrInsufficientBalance   = errors.New("insufficient balance")
	ErrWalletBalanceTooLarge = errors.New("initial balance too large")
)

type walletService struct {
	repo repositories.WalletRepository
	mu   *sync.Mutex
}

func NewWalletService(repo repositories.WalletRepository) WalletService {
	return &walletService{repo: repo, mu: &sync.Mutex{}}
}

func (s *walletService) GetAllWallets(userID uint) ([]models.Wallet, error) {
	return s.repo.FindAll(userID)
}

func (s *walletService) GetWalletByID(id uint, userID uint) (*models.Wallet, error) {
	return s.repo.FindByID(id, userID)
}

func (s *walletService) CreateWallet(userID uint, name string, initialBalance float64) (*models.Wallet, error) {
	name = sanitizeDisplayName(name)
	if name == "" {
		return nil, ErrWalletNameEmpty
	}
	if initialBalance < 0 {
		return nil, ErrWalletBalanceNegative
	}
	if !validMoneyAmount(initialBalance, true) {
		return nil, ErrWalletBalanceTooLarge
	}

	existing, _ := s.repo.FindByName(name, userID)
	if existing != nil {
		return nil, ErrWalletAlreadyExists
	}

	wallet := &models.Wallet{
		UserID:  userID,
		Name:    name,
		Balance: initialBalance,
	}
	err := s.repo.Create(wallet)
	if err != nil {
		return nil, err
	}
	return wallet, nil
}

func (s *walletService) UpdateWalletBalance(id uint, userID uint, amount float64, transactionType string) error {
	if !validMoneyAmount(amount, false) {
		return ErrWalletBalanceTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	wallet, err := s.repo.FindByID(id, userID)
	if err != nil {
		return ErrWalletNotFound
	}

	switch transactionType {
	case "income":
		wallet.Balance += amount
	case "expense":
		if wallet.Balance < amount {
			return ErrInsufficientBalance
		}
		wallet.Balance -= amount
	default:
		return errors.New("invalid transaction type, must be 'income' or 'expense'")
	}

	err = s.repo.UpdateBalance(id, userID, wallet.Balance)
	if err != nil {
		return fmt.Errorf("failed to update wallet balance for id %d: %w", id, err)
	}
	return nil
}
