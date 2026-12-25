package services

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"money-tracker-ai/models"
	"money-tracker-ai/repositories"
)

type TransactionService interface {
	ProcessChatMessage(userID uint, userMessage string, history []models.ChatHistoryItem) (*models.ChatResponse, error)
	ListTransactions(userID uint, limit, offset int) (*models.TransactionListResponse, error)
	CancelTransaction(userID, transactionID uint) (*models.CancelTransactionResult, error)
}

type transactionService struct {
	aiSvc        AIService
	walletRepo   repositories.WalletRepository
	categoryRepo repositories.CategoryRepository
	db           *gorm.DB
	mu           sync.Mutex
}

func NewTransactionService(
	aiSvc AIService,
	walletRepo repositories.WalletRepository,
	categoryRepo repositories.CategoryRepository,
	db *gorm.DB,
) TransactionService {
	return &transactionService{
		aiSvc:        aiSvc,
		walletRepo:   walletRepo,
		categoryRepo: categoryRepo,
		db:           db,
	}
}

func (s *transactionService) getOrCreateWallet(userID uint, rawName string, initialBalance float64) (*models.Wallet, error) {
	if !validMoneyAmount(initialBalance, true) {
		return nil, fmt.Errorf("invalid initial balance")
	}
	name := sanitizeDisplayName(rawName)
	if name == "" {
		name = "Cash"
	} else {
		name = strings.Title(strings.ToLower(name))
	}

	wallet, err := s.walletRepo.FindByName(name, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			wallet = &models.Wallet{UserID: userID, Name: name, Balance: initialBalance}
			if createErr := s.walletRepo.Create(wallet); createErr != nil {
				return nil, fmt.Errorf("failed to create wallet %s: %w", name, createErr)
			}
			return wallet, nil
		}
		return nil, fmt.Errorf("failed to find wallet %s: %w", name, err)
	}
	return wallet, nil
}

func (s *transactionService) ProcessChatMessage(userID uint, userMessage string, history []models.ChatHistoryItem) (*models.ChatResponse, error) {
	// Give the AI the user's existing wallet/category names (names only,
	// never balances) so it reuses their exact spelling instead of creating
	// near-duplicates. A lookup failure only loses that hint.
	walletNames := []string{}
	if wallets, err := s.walletRepo.FindAll(userID); err != nil {
		log.Printf("[WARN] failed to load wallet names for AI prompt: %v", err)
	} else {
		for _, wallet := range wallets {
			walletNames = append(walletNames, wallet.Name)
		}
		walletNames = dedupeNames(walletNames)
	}
	categoryNames := []string{}
	if categories, err := s.categoryRepo.FindAll(userID); err != nil {
		log.Printf("[WARN] failed to load category names for AI prompt: %v", err)
	} else {
		for _, category := range categories {
			categoryNames = append(categoryNames, category.Name)
		}
		categoryNames = dedupeNames(categoryNames)
	}

	intent, err := s.aiSvc.ParseIntentPrompt(userMessage, sanitizeChatHistory(history), userID, walletNames, categoryNames)
	if err != nil {
		return nil, fmt.Errorf("failed to parse intent: %w", err)
	}

	if len(intent.Actions) > maxChatActions {
		return &models.ChatResponse{
			Success:      false,
			Message:      "Terlalu banyak item dalam satu pesan. Kirim dalam beberapa pesan terpisah ya.",
			ParsedIntent: intent,
		}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	switch intent.Intent {
	case models.IntentManageWallet:
		var lastUpdatedWallet *models.Wallet
		var msgs []string
		executed := false

		for _, act := range intent.Actions {
			switch act.Action {
			case models.ActionCreateWallet, models.ActionSetBalance:
				if !validMoneyAmount(act.Balance, true) {
					msgs = append(msgs, "Nominal saldo tidak valid, jadi tidak saya ubah.")
					continue
				}
				executed = true
				wallet, err := s.getOrCreateWallet(userID, act.Wallet, act.Balance)
				if err != nil {
					return nil, err
				}
				if wallet.Balance != act.Balance {
					if err := s.walletRepo.UpdateBalance(wallet.ID, userID, act.Balance); err != nil {
						return nil, fmt.Errorf("failed to set balance for %s: %w", wallet.Name, err)
					}
					wallet.Balance = act.Balance
					msgs = append(msgs, fmt.Sprintf("Saldo wallet %s berhasil diperbarui menjadi Rp %.0f.", wallet.Name, wallet.Balance))
				} else {
					msgs = append(msgs, fmt.Sprintf("Wallet %s berhasil dibuat dengan saldo Rp %.0f.", wallet.Name, wallet.Balance))
				}
				lastUpdatedWallet = wallet

			case models.ActionDeleteWallet:
				name := strings.Title(strings.ToLower(sanitizeDisplayName(act.Wallet)))
				// Destructive: only when the user's own LATEST message
				// explicitly asks to delete this named wallet (see
				// chat_validation.go). Conversation history never counts.
				if !explicitDeleteWallet(userMessage, act.Wallet) && !explicitDeleteWallet(userMessage, name) {
					msgs = append(msgs, "Untuk menghapus wallet, tulis eksplisit misalnya 'hapus wallet "+name+"'.")
					continue
				}
				executed = true
				wallet, err := s.walletRepo.FindByName(name, userID)
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						msgs = append(msgs, fmt.Sprintf("Wallet %s tidak ditemukan.", name))
					} else {
						return nil, fmt.Errorf("failed to find wallet %s: %w", name, err)
					}
				} else {
					if err := s.walletRepo.Delete(wallet.ID, userID); err != nil {
						return nil, fmt.Errorf("failed to delete wallet %s: %w", name, err)
					}
					msgs = append(msgs, fmt.Sprintf("Wallet %s berhasil dihapus.", wallet.Name))
				}
			}
		}

		return &models.ChatResponse{
			Success:       executed,
			Message:       strings.Join(msgs, " "),
			UpdatedWallet: lastUpdatedWallet,
			ParsedIntent:  intent,
		}, nil

	case models.IntentRecordTransaction:
		// Validate every AI action before executing any of them, so a
		// bad amount/type cannot leave a half-applied message behind.
		// Negative amounts are especially dangerous: an "expense" of
		// -100000 would otherwise increase the balance.
		for _, act := range intent.Actions {
			if (act.Action != "" && act.Action != models.ActionAddTransaction) ||
				!validMoneyAmount(act.Amount, false) ||
				(act.Type != models.TransactionTypeIncome && act.Type != models.TransactionTypeExpense) {
				return &models.ChatResponse{
					Success:      false,
					Message:      "Nominal atau jenis transaksinya tidak valid, jadi tidak saya catat. Coba tulis ulang dengan nominal yang jelas ya.",
					ParsedIntent: intent,
				}, nil
			}
		}
		var savedTransactions []*models.Transaction
		var lastWallet *models.Wallet
		var msgs []string

		for _, act := range intent.Actions {
			wallet, err := s.getOrCreateWallet(userID, act.Wallet, 0)
			if err != nil {
				return nil, err
			}

			catName := sanitizeDisplayName(act.Category)
			if catName == "" {
				catName = "Lainnya"
			}
			category, err := s.categoryRepo.FindByName(catName, userID)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					uid := userID
					category = &models.Category{
						UserID: &uid,
						Name:   catName,
						Type:   string(act.Type),
					}
					if createErr := s.categoryRepo.Create(category); createErr != nil {
						return nil, fmt.Errorf("failed to create category: %w", createErr)
					}
				} else {
					return nil, fmt.Errorf("failed to find category: %w", err)
				}
			}

			var savedTx *models.Transaction
			dbErr := s.db.Transaction(func(tx *gorm.DB) error {
				// Atomic relative update with the balance guard in the
				// WHERE clause: concurrent chats (other instances, the
				// mutex above is per-process) cannot lose each other's
				// updates or overdraw the wallet.
				update := tx.Model(&models.Wallet{}).Where("id = ? AND user_id = ?", wallet.ID, userID)
				switch act.Type {
				case models.TransactionTypeExpense:
					update = update.Where("balance >= ?", act.Amount).
						Update("balance", gorm.Expr("balance - ?", act.Amount))
				case models.TransactionTypeIncome:
					update = update.Update("balance", gorm.Expr("balance + ?", act.Amount))
				default:
					return fmt.Errorf("invalid transaction type: %s", act.Type)
				}
				if update.Error != nil {
					return fmt.Errorf("failed to update wallet balance: %w", update.Error)
				}
				if update.RowsAffected == 0 {
					if act.Type == models.TransactionTypeExpense {
						return ErrInsufficientBalance
					}
					return ErrWalletNotFound
				}
				// Re-read the authoritative balance for the reply.
				var fresh models.Wallet
				if err := tx.Select("balance").First(&fresh, wallet.ID).Error; err != nil {
					return fmt.Errorf("failed to read wallet balance: %w", err)
				}
				wallet.Balance = fresh.Balance

				savedTx = &models.Transaction{
					WalletID:    wallet.ID,
					CategoryID:  category.ID,
					Amount:      act.Amount,
					Type:        string(act.Type),
					Description: truncateRunes(sanitizeDisplayName(act.Description), 500),
				}
				if err := tx.Create(savedTx).Error; err != nil {
					return fmt.Errorf("failed to save transaction: %w", err)
				}
				return nil
			})

			if dbErr != nil {
				return nil, dbErr
			}

			savedTransactions = append(savedTransactions, savedTx)
			lastWallet = wallet

			actionWord := "pengeluaran"
			if string(act.Type) == "income" {
				actionWord = "pemasukan"
			}
			msgs = append(msgs, fmt.Sprintf("Berhasil mencatat %s %s sebesar Rp %.0f dari %s.", actionWord, category.Name, act.Amount, wallet.Name))

			if string(act.Type) == "expense" {
				now := time.Now()
				startDate := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
				nextMonthStart := startDate.AddDate(0, 1, 0)

				var totalExpense float64
				if err := s.db.Table("transactions").
					Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
					Where("transactions.category_id = ? AND transactions.type = ? AND transactions.created_at >= ? AND transactions.created_at < ? AND wallets.user_id = ?", category.ID, "expense", startDate, nextMonthStart, userID).
					Select("COALESCE(SUM(transactions.amount), 0)").Scan(&totalExpense).Error; err != nil {
					log.Printf("[WARN] failed to check budget total expense: %v", err)
				} else if category.BudgetLimit > 0 && totalExpense > category.BudgetLimit {
					warningMsg := fmt.Sprintf("\n⚠️ PERINGATAN: Pengeluaran kategori %s bulan ini sudah mencapai Rp %.0f (Batas Budget: Rp %.0f).",
						category.Name, totalExpense, category.BudgetLimit)
					msgs = append(msgs, warningMsg)
				}
			}
		}

		firstTx := (*models.Transaction)(nil)
		if len(savedTransactions) > 0 {
			firstTx = savedTransactions[0]
		}

		finalMsg := strings.Join(msgs, " ")
		if lastWallet != nil {
			finalMsg += fmt.Sprintf(" Sisa saldo %s kamu sekarang Rp %.0f.", lastWallet.Name, lastWallet.Balance)
		}

		return &models.ChatResponse{
			Success:       true,
			Message:       finalMsg,
			Transaction:   firstTx,
			Transactions:  savedTransactions,
			UpdatedWallet: lastWallet,
			ParsedIntent:  intent,
		}, nil

	case models.IntentQueryFinance:
		msg, success, err := s.handleFinanceQuery(userID, intent.Query)
		if err != nil {
			return nil, err
		}
		return &models.ChatResponse{
			Success:      success,
			Message:      msg,
			ParsedIntent: intent,
		}, nil

	case models.IntentCancelTransaction:
		// Latest message only: history must not authorise a cancellation.
		if !explicitCancel(userMessage) {
			return &models.ChatResponse{
				Success:      false,
				Message:      "Untuk membatalkan transaksi terakhir, tulis eksplisit misalnya 'batalkan transaksi terakhir'.",
				ParsedIntent: intent,
			}, nil
		}
		result, err := s.cancelLatestTransaction(userID)
		if err != nil {
			if errors.Is(err, ErrNoTransactionToCancel) ||
				errors.Is(err, ErrTransactionNotFound) ||
				errors.Is(err, ErrCancelInsufficientBalance) ||
				errors.Is(err, ErrTransferPairNotFound) {
				return &models.ChatResponse{
					Success:      false,
					Message:      err.Error(),
					ParsedIntent: intent,
				}, nil
			}
			return nil, err
		}
		updatedWallet := result.Wallets[0]
		return &models.ChatResponse{
			Success:       true,
			Message:       cancelSuccessMessage(result),
			UpdatedWallet: &updatedWallet,
			ParsedIntent:  intent,
		}, nil

	case models.IntentConversation:
		msg := truncateRunes(strings.TrimSpace(intent.Reply), maxReplyRunes)
		if msg == "" {
			msg = "Halo! Saya Money Tracker AI. Tulis transaksimu dengan bahasa sehari-hari, atau kirim /help untuk panduan."
		}
		return &models.ChatResponse{
			Success:      true,
			Message:      msg,
			ParsedIntent: intent,
		}, nil

	default:
		return &models.ChatResponse{
			Success:      false,
			Message:      "Maaf, saya tidak mengerti perintah tersebut. Kirim /help untuk melihat yang bisa saya lakukan.",
			ParsedIntent: intent,
		}, nil
	}
}
