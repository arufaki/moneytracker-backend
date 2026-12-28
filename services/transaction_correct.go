package services

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"money-tracker-ai/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrCorrectionNotFound     = errors.New("transaksi yang mau diralat tidak ketemu")
	ErrCorrectionAmbiguous    = errors.New("ralatnya ambigu")
	ErrCorrectionTransfer     = errors.New("transfer tidak bisa diralat nominalnya")
	ErrCorrectionInsufficient = errors.New("saldo tidak cukup untuk ralat ini")
	ErrCorrectionWallet       = errors.New("wallet tujuan ralat tidak ketemu")
)

type correctionResult struct {
	Transaction models.Transaction
	Wallet      models.Wallet
	OldAmount   float64
	NewAmount   float64
	// Candidates describes the ambiguous matches for a clarification
	// reply when ErrCorrectionAmbiguous is returned.
	Candidates []string
}

type correctionCandidate struct {
	models.Transaction
	CategoryName string
}

// normalizeWords lowercases and keeps only letters/digits/spaces so
// description matching ignores punctuation and casing.
func normalizeWords(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

var correctionStopwords = map[string]bool{
	"beli": true, "bayar": true, "tadi": true, "yang": true,
	"transaksi": true, "terakhir": true, "harga": true, "harganya": true,
}

// pickCorrectionTarget chooses the transaction a correction refers to
// from the user's recent transactions (newest first). An empty target
// means the most recent transaction. A named target must match by
// description words; several different descriptions matching is
// ambiguous and asks for clarification instead of guessing.
func pickCorrectionTarget(recent []correctionCandidate, target string) (correctionCandidate, []string, error) {
	if len(recent) == 0 {
		return correctionCandidate{}, nil, ErrCorrectionNotFound
	}
	tokens := []string{}
	for _, tok := range strings.Fields(normalizeWords(target)) {
		if !correctionStopwords[tok] {
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 {
		return recent[0], nil, nil
	}
	joined := strings.Join(tokens, " ")
	var contains []correctionCandidate
	for _, cand := range recent {
		desc := normalizeWords(cand.Description)
		// Exact description (ignoring a leading beli/bayar) wins.
		trimmed := desc
		for _, prefix := range []string{"beli ", "bayar "} {
			trimmed = strings.TrimPrefix(trimmed, prefix)
		}
		if trimmed == joined || desc == joined {
			return cand, nil, nil
		}
		haystack := desc + " " + normalizeWords(cand.CategoryName)
		match := true
		for _, tok := range tokens {
			if !strings.Contains(haystack, tok) {
				match = false
				break
			}
		}
		if match {
			contains = append(contains, cand)
		}
	}
	if len(contains) == 0 {
		return correctionCandidate{}, nil, ErrCorrectionNotFound
	}
	distinct := map[string]bool{}
	for _, cand := range contains {
		distinct[normalizeWords(cand.Description)] = true
	}
	if len(distinct) > 1 {
		seen := map[string]bool{}
		var labels []string
		for _, cand := range contains {
			label := strings.TrimSpace(cand.Description)
			if label == "" {
				label = cand.CategoryName
			}
			if seen[label] {
				continue
			}
			seen[label] = true
			labels = append(labels, label)
			if len(labels) == 3 {
				break
			}
		}
		return correctionCandidate{}, labels, ErrCorrectionAmbiguous
	}
	return contains[0], nil, nil
}

// correctTransaction fixes one recorded transaction: new amount (and
// optionally description/category/wallet), adjusting wallet balances
// by the difference in the same DB transaction. Transfer/top-up pairs
// are refused: changing one side would unbalance the pair.
func (s *transactionService) correctTransaction(userID uint, act models.ParsedAction) (*correctionResult, error) {
	var recent []correctionCandidate
	if err := s.db.Table("transactions").
		Select("transactions.*, categories.name AS category_name").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Joins("LEFT JOIN categories ON categories.id = transactions.category_id").
		Where("wallets.user_id = ?", userID).
		Order("transactions.created_at DESC, transactions.id DESC").
		Limit(50).
		Scan(&recent).Error; err != nil {
		return nil, fmt.Errorf("failed to load recent transactions: %w", err)
	}

	target, candidates, err := pickCorrectionTarget(recent, act.Target)
	if err != nil {
		if errors.Is(err, ErrCorrectionAmbiguous) {
			return &correctionResult{Candidates: candidates}, err
		}
		return nil, err
	}
	if isTransferCategory(target.CategoryName) {
		return nil, ErrCorrectionTransfer
	}

	var result *correctionResult
	err = s.db.Transaction(func(tx *gorm.DB) error {
		var locked models.Transaction
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&locked, target.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrCorrectionNotFound
			}
			return fmt.Errorf("failed to lock transaction: %w", err)
		}

		// Resolve the destination wallet (same wallet unless the user
		// named another existing one).
		destWalletID := locked.WalletID
		if name := sanitizeDisplayName(act.Wallet); name != "" {
			var dest models.Wallet
			if err := tx.Where("user_id = ? AND LOWER(name) = LOWER(?)", userID, name).
				First(&dest).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrCorrectionWallet
				}
				return fmt.Errorf("failed to find destination wallet: %w", err)
			}
			destWalletID = dest.ID
		}

		// Lock involved wallets in ID order.
		walletIDs := []uint{locked.WalletID}
		if destWalletID != locked.WalletID {
			walletIDs = append(walletIDs, destWalletID)
		}
		sort.Slice(walletIDs, func(i, j int) bool { return walletIDs[i] < walletIDs[j] })
		wallets := map[uint]*models.Wallet{}
		for _, id := range walletIDs {
			var wallet models.Wallet
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND user_id = ?", id, userID).
				First(&wallet).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrCorrectionNotFound
				}
				return fmt.Errorf("failed to lock wallet: %w", err)
			}
			w := wallet
			wallets[id] = &w
		}

		oldWallet := wallets[locked.WalletID]
		newWallet := wallets[destWalletID]
		oldAmount := locked.Amount

		// Reverse the old effect, then apply the new one.
		switch locked.Type {
		case string(models.TransactionTypeExpense):
			oldWallet.Balance += oldAmount
			newWallet.Balance -= act.Amount
		case string(models.TransactionTypeIncome):
			oldWallet.Balance -= oldAmount
			newWallet.Balance += act.Amount
		default:
			return fmt.Errorf("invalid transaction type: %s", locked.Type)
		}
		if oldWallet.Balance < 0 || newWallet.Balance < 0 {
			return ErrCorrectionInsufficient
		}

		updates := map[string]any{
			"amount":    act.Amount,
			"wallet_id": destWalletID,
		}
		if desc := sanitizeDisplayName(act.Description); desc != "" {
			updates["description"] = desc
		}
		if catName := sanitizeDisplayName(act.Category); catName != "" {
			var category models.Category
			err := tx.Where("(user_id = ? OR user_id IS NULL) AND LOWER(name) = LOWER(?) AND type = ?",
				userID, catName, locked.Type).First(&category).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				uid := userID
				category = models.Category{UserID: &uid, Name: catName, Type: locked.Type}
				if err := tx.Create(&category).Error; err != nil {
					return fmt.Errorf("failed to create category: %w", err)
				}
			} else if err != nil {
				return fmt.Errorf("failed to find category: %w", err)
			}
			updates["category_id"] = category.ID
		}

		for _, wallet := range wallets {
			if err := tx.Model(&models.Wallet{}).Where("id = ?", wallet.ID).
				Update("balance", wallet.Balance).Error; err != nil {
				return fmt.Errorf("failed to update wallet balance: %w", err)
			}
		}
		if err := tx.Model(&models.Transaction{}).Where("id = ?", locked.ID).
			Updates(updates).Error; err != nil {
			return fmt.Errorf("failed to update transaction: %w", err)
		}
		if err := tx.First(&locked, locked.ID).Error; err != nil {
			return fmt.Errorf("failed to reload transaction: %w", err)
		}

		result = &correctionResult{
			Transaction: locked,
			Wallet:      *newWallet,
			OldAmount:   oldAmount,
			NewAmount:   act.Amount,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// correctionErrorMessage turns known correction failures into a clear
// reply (clarification questions included); unknown errors return
// known=false so the caller surfaces them as real failures.
func correctionErrorMessage(err error, result *correctionResult, p displayPrefs) (string, bool) {
	switch {
	case errors.Is(err, ErrCorrectionAmbiguous):
		options := ""
		if result != nil && len(result.Candidates) > 0 {
			options = ": " + strings.Join(result.Candidates, ", ")
		}
		return p.f(
			"Yang mau diralat yang mana%s? Sebutkan nama transaksinya lebih spesifik ya.",
			"Which one should I correct%s? Please name the transaction more specifically.",
			options), true
	case errors.Is(err, ErrCorrectionNotFound):
		return p.t(
			"Transaksi yang mau diralat tidak ketemu di catatan terakhirmu. Sebutkan nama transaksinya, misalnya 'ralat, beli matrai tadi 12k harganya'.",
			"I couldn't find that transaction in your recent records. Name it, e.g. 'ralat, beli matrai tadi 12k harganya'."), true
	case errors.Is(err, ErrCorrectionTransfer):
		return p.t(
			"Nominal transfer/top up antar dompet tidak bisa diralat, karena dua sisinya harus seimbang. Kalau memang salah, batalkan transfernya lalu catat ulang dengan nominal yang benar.",
			"A transfer/top-up between wallets can't be corrected, because both sides must stay balanced. If it's wrong, cancel the transfer and record it again with the right amount."), true
	case errors.Is(err, ErrCorrectionInsufficient):
		return p.t(
			"Saldo dompetnya tidak cukup untuk ralat sebesar itu, jadi tidak saya ubah.",
			"The wallet balance isn't enough for a correction that large, so I didn't change it."), true
	case errors.Is(err, ErrCorrectionWallet):
		return p.t(
			"Dompet tujuan ralatnya tidak ketemu. Sebutkan nama dompet yang sudah ada ya.",
			"I couldn't find that destination wallet. Please name an existing wallet."), true
	}
	return "", false
}
