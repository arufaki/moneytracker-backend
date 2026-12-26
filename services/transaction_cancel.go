package services

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"money-tracker-ai/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// transferPairWindow is the maximum created_at gap between the two sides of
// a transfer/top-up for them to be recognised as a pair when cancelling.
const transferPairWindow = 2 * time.Minute

func oppositeTransactionType(txType string) (string, error) {
	switch txType {
	case string(models.TransactionTypeExpense):
		return string(models.TransactionTypeIncome), nil
	case string(models.TransactionTypeIncome):
		return string(models.TransactionTypeExpense), nil
	default:
		return "", fmt.Errorf("invalid transaction type: %s", txType)
	}
}

// pickNearestCounterpart chooses the candidate closest in time to target;
// ties go to the lowest ID so the choice is deterministic.
func pickNearestCounterpart(target models.Transaction, candidates []models.Transaction) models.Transaction {
	best := candidates[0]
	bestDiff := best.CreatedAt.Sub(target.CreatedAt)
	if bestDiff < 0 {
		bestDiff = -bestDiff
	}
	for _, candidate := range candidates[1:] {
		diff := candidate.CreatedAt.Sub(target.CreatedAt)
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff || (diff == bestDiff && candidate.ID < best.ID) {
			best = candidate
			bestDiff = diff
		}
	}
	return best
}

// CancelTransaction atomically cancels one of the user's transactions and
// reverses its effect on the wallet balance. Cancelling an expense refunds
// the wallet; cancelling income is refused with ErrCancelInsufficientBalance
// when the balance no longer covers it. A Transfer/Top Up transaction must
// have an exact counterpart (same user, amount and category, opposite type,
// different wallet, created within transferPairWindow); both sides are then
// cancelled together, otherwise ErrTransferPairNotFound is returned and
// nothing is deleted. Unknown or other users' transactions return
// ErrTransactionNotFound.
func (s *transactionService) CancelTransaction(userID, transactionID uint) (*models.CancelTransactionResult, error) {
	var result *models.CancelTransactionResult

	err := s.db.Transaction(func(tx *gorm.DB) error {
		var target models.Transaction
		if err := tx.First(&target, transactionID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrTransactionNotFound
			}
			return fmt.Errorf("failed to find transaction: %w", err)
		}

		// Ownership is via the wallet; another user's transaction is
		// reported as not found.
		var targetWallet models.Wallet
		if err := tx.Where("id = ? AND user_id = ?", target.WalletID, userID).First(&targetWallet).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrTransactionNotFound
			}
			return fmt.Errorf("failed to find wallet: %w", err)
		}

		categoryName := ""
		var category models.Category
		if err := tx.First(&category, target.CategoryID).Error; err == nil {
			categoryName = category.Name
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("failed to find category: %w", err)
		}

		involved := []models.Transaction{target}
		if isTransferCategory(categoryName) {
			opposite, err := oppositeTransactionType(target.Type)
			if err != nil {
				return err
			}
			var candidates []models.Transaction
			if err := tx.Table("transactions").
				Select("transactions.*").
				Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
				Where("wallets.user_id = ? AND transactions.id <> ? AND transactions.amount = ? AND transactions.category_id = ? AND transactions.type = ? AND transactions.wallet_id <> ? AND transactions.created_at >= ? AND transactions.created_at <= ?",
					userID, target.ID, target.Amount, target.CategoryID, opposite, target.WalletID,
					target.CreatedAt.Add(-transferPairWindow), target.CreatedAt.Add(transferPairWindow)).
				Find(&candidates).Error; err != nil {
				return fmt.Errorf("failed to find transfer counterpart: %w", err)
			}
			if len(candidates) == 0 {
				return ErrTransferPairNotFound
			}
			involved = append(involved, pickNearestCounterpart(target, candidates))
		}

		// Lock the transaction rows in ID order so concurrent cancels of
		// either side of a transfer cannot deadlock.
		ids := make([]uint, 0, len(involved))
		for _, txn := range involved {
			ids = append(ids, txn.ID)
		}
		var locked []models.Transaction
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id IN ?", ids).Order("id ASC").Find(&locked).Error; err != nil {
			return fmt.Errorf("failed to lock transactions: %w", err)
		}
		if len(locked) != len(involved) {
			for _, txn := range locked {
				if txn.ID == target.ID {
					return ErrTransferPairNotFound
				}
			}
			return ErrTransactionNotFound
		}
		lockedByID := make(map[uint]models.Transaction, len(locked))
		for _, txn := range locked {
			lockedByID[txn.ID] = txn
		}

		// Lock the involved wallets, also in ID order.
		walletIDSet := make(map[uint]bool)
		for _, txn := range involved {
			walletIDSet[txn.WalletID] = true
		}
		walletIDs := make([]uint, 0, len(walletIDSet))
		for id := range walletIDSet {
			walletIDs = append(walletIDs, id)
		}
		sort.Slice(walletIDs, func(i, j int) bool { return walletIDs[i] < walletIDs[j] })

		var wallets []models.Wallet
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id IN ? AND user_id = ?", walletIDs, userID).Order("id ASC").Find(&wallets).Error; err != nil {
			return fmt.Errorf("failed to lock wallets: %w", err)
		}
		if len(wallets) != len(walletIDs) {
			return ErrTransactionNotFound
		}
		walletByID := make(map[uint]*models.Wallet, len(wallets))
		for i := range wallets {
			walletByID[wallets[i].ID] = &wallets[i]
		}

		// Compute every reversal before writing anything.
		type pendingUpdate struct {
			wallet     *models.Wallet
			newBalance float64
		}
		updates := make([]pendingUpdate, 0, len(involved))
		for _, txn := range involved {
			lockedTxn := lockedByID[txn.ID]
			wallet := walletByID[lockedTxn.WalletID]
			newBalance, err := reversalBalance(wallet.Balance, lockedTxn.Amount, lockedTxn.Type)
			if err != nil {
				if errors.Is(err, ErrCancelInsufficientBalance) {
					return fmt.Errorf("%w Saldo %s sekarang %s, sedangkan pemasukan yang dibatalkan %s.",
						ErrCancelInsufficientBalance, wallet.Name, formatRupiah(wallet.Balance), formatRupiah(lockedTxn.Amount))
				}
				return err
			}
			updates = append(updates, pendingUpdate{wallet: wallet, newBalance: newBalance})
		}

		for _, update := range updates {
			if err := tx.Model(&models.Wallet{}).
				Where("id = ? AND user_id = ?", update.wallet.ID, userID).
				Update("balance", update.newBalance).Error; err != nil {
				return fmt.Errorf("failed to update wallet balance: %w", err)
			}
			update.wallet.Balance = update.newBalance
		}

		deleted := tx.Where("id IN ?", ids).Delete(&models.Transaction{})
		if deleted.Error != nil {
			return fmt.Errorf("failed to delete transaction: %w", deleted.Error)
		}
		if deleted.RowsAffected != int64(len(ids)) {
			return ErrTransactionNotFound
		}

		result = &models.CancelTransactionResult{
			CancelledIDs: make([]uint, 0, len(involved)),
			Wallets:      make([]models.Wallet, 0, len(wallets)),
			Cancelled:    make([]models.TransactionListItem, 0, len(involved)),
		}
		seenWallet := make(map[uint]bool)
		for _, txn := range involved {
			lockedTxn := lockedByID[txn.ID]
			wallet := walletByID[lockedTxn.WalletID]
			result.CancelledIDs = append(result.CancelledIDs, lockedTxn.ID)
			result.Cancelled = append(result.Cancelled, models.TransactionListItem{
				ID:           lockedTxn.ID,
				WalletID:     lockedTxn.WalletID,
				WalletName:   wallet.Name,
				CategoryID:   lockedTxn.CategoryID,
				CategoryName: categoryName,
				Amount:       lockedTxn.Amount,
				Type:         lockedTxn.Type,
				Description:  lockedTxn.Description,
				CreatedAt:    lockedTxn.CreatedAt,
			})
			if !seenWallet[wallet.ID] {
				seenWallet[wallet.ID] = true
				result.Wallets = append(result.Wallets, *wallet)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// cancelLatestTransaction cancels the user's most recent transaction, using
// the same rules as CancelTransaction.
func (s *transactionService) cancelLatestTransaction(userID uint) (*models.CancelTransactionResult, error) {
	var rows []struct{ ID uint }
	if err := s.historyBaseQuery(userID).
		Select("transactions.id AS id").
		Order("transactions.created_at DESC, transactions.id DESC").
		Limit(1).
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("failed to find latest transaction: %w", err)
	}
	if len(rows) == 0 {
		return nil, ErrNoTransactionToCancel
	}
	return s.CancelTransaction(userID, rows[0].ID)
}

// transactionLabel renders "Beli bakso (Makanan)" from description/category.
func transactionLabel(item models.TransactionListItem, lang string) string {
	label := strings.TrimSpace(item.Description)
	category := strings.TrimSpace(item.CategoryName)
	if label == "" {
		label = category
	}
	if label == "" {
		if item.Type == string(models.TransactionTypeIncome) {
			return text(lang, "Pemasukan", "Income")
		}
		return text(lang, "Pengeluaran", "Expense")
	}
	if category != "" && !strings.EqualFold(label, category) {
		return fmt.Sprintf("%s (%s)", label, category)
	}
	return label
}

// cancelSuccessMessage describes what was cancelled and the resulting
// wallet balance(s) for the chat reply.
func cancelSuccessMessage(result *models.CancelTransactionResult, p displayPrefs) string {
	balanceByWalletID := make(map[uint]float64, len(result.Wallets))
	for _, wallet := range result.Wallets {
		balanceByWalletID[wallet.ID] = wallet.Balance
	}

	if len(result.Cancelled) == 2 {
		var source, destination models.TransactionListItem
		for _, item := range result.Cancelled {
			if item.Type == string(models.TransactionTypeExpense) {
				source = item
			} else {
				destination = item
			}
		}
		word := strings.TrimSpace(source.CategoryName)
		if word == "" {
			word = "Transfer"
		}
		return p.f("%s sebesar %s dari %s ke %s dibatalkan. Saldo %s sekarang %s, saldo %s sekarang %s.",
			"The %s of %s from %s to %s has been cancelled. %s balance is now %s, %s balance is now %s.",
			word, p.money(source.Amount), source.WalletName, destination.WalletName,
			source.WalletName, p.money(balanceByWalletID[source.WalletID]),
			destination.WalletName, p.money(balanceByWalletID[destination.WalletID]))
	}

	item := result.Cancelled[0]
	return p.f("Transaksi terakhir dibatalkan: %s · %s · %s. Saldo %s sekarang %s.",
		"Last transaction cancelled: %s · %s · %s. %s balance is now %s.",
		transactionLabel(item, p.lang), item.WalletName, p.signedMoney(item.Amount, item.Type),
		item.WalletName, p.money(balanceByWalletID[item.WalletID]))
}
