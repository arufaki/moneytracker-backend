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
	ListTransactions(userID uint, limit, offset int, date string) (*models.TransactionListResponse, error)
	CancelTransaction(userID, transactionID uint) (*models.CancelTransactionResult, error)
}

type transactionService struct {
	aiSvc        AIService
	walletRepo   repositories.WalletRepository
	categoryRepo repositories.CategoryRepository
	db           *gorm.DB
	currencySvc  CurrencyService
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
		currencySvc:  NewCurrencyService(),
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
	// Bahasa profil menentukan bahasa jawaban; konfirmasi mutasi
	// tetap nominal IDR (p), query_finance memakai mata uang
	// tampilan (displayPrefsFor di handleFinanceQuery).
	lang, _ := s.userPrefs(userID)
	p := confirmationPrefs(lang)

	// /help dijawab deterministik sesuai bahasa profil.
	if isHelpRequest(userMessage) {
		help := helpText(lang)
		return &models.ChatResponse{
			Success:      true,
			Message:      help,
			ParsedIntent: &models.ParsedIntent{Intent: models.IntentConversation, Reply: help, Actions: []models.ParsedAction{}},
		}, nil
	}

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

	intent, err := s.aiSvc.ParseIntentPrompt(userMessage, sanitizeChatHistory(history), userID, walletNames, categoryNames, lang)
	if err != nil {
		return nil, fmt.Errorf("failed to parse intent: %w", err)
	}

	if len(intent.Actions) > maxChatActions {
		return &models.ChatResponse{
			Success:      false,
			Message:      p.t("Terlalu banyak item dalam satu pesan. Kirim dalam beberapa pesan terpisah ya.", "Too many items in one message. Please send them in separate messages."),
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
					msgs = append(msgs, p.t("Nominal saldo tidak valid, jadi tidak saya ubah.", "That balance amount isn't valid, so I didn't change it."))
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
					msgs = append(msgs, p.f("Saldo wallet %s berhasil diperbarui menjadi %s.", "%s wallet balance updated to %s.", wallet.Name, p.money(wallet.Balance)))
				} else {
					msgs = append(msgs, p.f("Wallet %s berhasil dibuat dengan saldo %s.", "Wallet %s created with a balance of %s.", wallet.Name, p.money(wallet.Balance)))
				}
				lastUpdatedWallet = wallet

			case models.ActionDeleteWallet:
				name := strings.Title(strings.ToLower(sanitizeDisplayName(act.Wallet)))
				// Destructive: only when the user's own LATEST message
				// explicitly asks to delete this named wallet (see
				// chat_validation.go). Conversation history never counts.
				if !explicitDeleteWallet(userMessage, act.Wallet) && !explicitDeleteWallet(userMessage, name) {
					msgs = append(msgs, p.f("Untuk menghapus wallet, tulis eksplisit misalnya 'hapus wallet %s'.", "To delete a wallet, write it explicitly, e.g. 'hapus wallet %s'.", name))
					continue
				}
				executed = true
				wallet, err := s.walletRepo.FindByName(name, userID)
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						msgs = append(msgs, p.f("Wallet %s tidak ditemukan.", "Wallet %s not found.", name))
					} else {
						return nil, fmt.Errorf("failed to find wallet %s: %w", name, err)
					}
				} else {
					if err := s.walletRepo.Delete(wallet.ID, userID); err != nil {
						return nil, fmt.Errorf("failed to delete wallet %s: %w", name, err)
					}
					msgs = append(msgs, p.f("Wallet %s berhasil dihapus.", "Wallet %s deleted.", wallet.Name))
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
					Message:      p.t("Nominal atau jenis transaksinya tidak valid, jadi tidak saya catat. Coba tulis ulang dengan nominal yang jelas ya.", "That amount or transaction type isn't valid, so I didn't record it. Please rewrite it with a clear amount."),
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

			actionWord := p.t("pengeluaran", "expense")
			if string(act.Type) == "income" {
				actionWord = p.t("pemasukan", "income")
			}
			msgs = append(msgs, p.f("Berhasil mencatat %s %s sebesar %s dari %s.", "Recorded %s %s of %s from %s.", actionWord, category.Name, p.money(act.Amount), wallet.Name))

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
					warningMsg := p.f("\n⚠️ PERINGATAN: Pengeluaran kategori %s bulan ini sudah mencapai %s (Batas Budget: %s).", "\n⚠️ WARNING: %s category spending this month has reached %s (Budget limit: %s).",
						category.Name, p.money(totalExpense), p.money(category.BudgetLimit))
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
			finalMsg += p.f(" Sisa saldo %s kamu sekarang %s.", " Your remaining %s balance is now %s.", lastWallet.Name, p.money(lastWallet.Balance))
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
				Message:      p.t("Untuk membatalkan transaksi terakhir, tulis eksplisit misalnya 'batalkan transaksi terakhir'.", "To cancel the last transaction, write it explicitly, e.g. 'batalkan transaksi terakhir'."),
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
					Message:      cancelErrorMessage(err, p),
					ParsedIntent: intent,
				}, nil
			}
			return nil, err
		}
		updatedWallet := result.Wallets[0]
		return &models.ChatResponse{
			Success:       true,
			Message:       cancelSuccessMessage(result, p),
			UpdatedWallet: &updatedWallet,
			ParsedIntent:  intent,
		}, nil

	case models.IntentCorrectTransaction:
		// Latest message only: history must not authorise a correction.
		if !explicitCorrection(userMessage) {
			return &models.ChatResponse{
				Success:      false,
				Message:      p.t("Untuk meralat transaksi, tulis eksplisit misalnya 'ralat, beli matrai tadi 12k harganya'.", "To correct a transaction, write it explicitly, e.g. 'ralat, beli matrai tadi 12k harganya'."),
				ParsedIntent: intent,
			}, nil
		}
		if len(intent.Actions) != 1 || intent.Actions[0].Action != models.ActionCorrectTransaction ||
			!validMoneyAmount(intent.Actions[0].Amount, false) {
			return &models.ChatResponse{
				Success:      false,
				Message:      p.t("Nominal ralatnya berapa? Sebutkan harga yang benar, misalnya 'ralat, beli matrai tadi 12k harganya'.", "What's the corrected amount? Mention the right price, e.g. 'ralat, beli matrai tadi 12k harganya'."),
				ParsedIntent: intent,
			}, nil
		}
		result, err := s.correctTransaction(userID, intent.Actions[0])
		if err != nil {
			msg, known := correctionErrorMessage(err, result, p)
			if !known {
				return nil, err
			}
			return &models.ChatResponse{
				Success:      false,
				Message:      msg,
				ParsedIntent: intent,
			}, nil
		}
		dp := s.displayPrefsFor(userID)
		title := strings.TrimSpace(result.Transaction.Description)
		if title == "" {
			title = p.t("Transaksi", "Transaction")
		}
		updatedWallet := result.Wallet
		return &models.ChatResponse{
			Success: true,
			Message: dp.f(
				"Sudah diralat: %s %s → %s. Saldo %s sekarang %s.",
				"Corrected: %s %s → %s. Your %s balance is now %s.",
				title, dp.money(result.OldAmount), dp.money(result.NewAmount),
				updatedWallet.Name, dp.money(updatedWallet.Balance)),
			Transaction:   &result.Transaction,
			UpdatedWallet: &updatedWallet,
			ParsedIntent:  intent,
		}, nil

	case models.IntentConversation:
		msg := truncateRunes(strings.TrimSpace(intent.Reply), maxReplyRunes)
		if msg == "" {
			msg = p.t("Halo! Saya Money Tracker AI. Tulis transaksimu dengan bahasa sehari-hari, atau kirim /help untuk panduan.", "Hi! I'm Money Tracker AI. Write your transactions in everyday language, or send /help for a guide.")
		}
		return &models.ChatResponse{
			Success:      true,
			Message:      msg,
			ParsedIntent: intent,
		}, nil

	default:
		return &models.ChatResponse{
			Success:      false,
			Message:      p.t("Maaf, saya tidak mengerti perintah tersebut. Kirim /help untuk melihat yang bisa saya lakukan.", "Sorry, I don't understand that command. Send /help to see what I can do."),
			ParsedIntent: intent,
		}, nil
	}
}
