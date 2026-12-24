package services

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	_ "time/tzdata"

	"money-tracker-ai/models"

	"gorm.io/gorm"
)

// Sentinel errors for transaction cancellation. Their messages are shown to
// the user as-is (chat and DELETE /api/transactions/:id), so they are clear
// Bahasa Indonesia; callers may wrap them with extra detail via %w.
var (
	ErrTransactionNotFound       = errors.New("Transaksi tidak ditemukan.")
	ErrCancelInsufficientBalance = errors.New("Transaksi tidak bisa dibatalkan karena saldo wallet tidak cukup untuk mengembalikan pemasukan ini.")
	ErrTransferPairNotFound      = errors.New("Transaksi transfer/top up ini tidak bisa dibatalkan karena pasangan transaksinya tidak ditemukan.")
	ErrNoTransactionToCancel     = errors.New("Tidak ada transaksi yang bisa dibatalkan.")
)

// jakartaLocation is the timezone for all day/month boundaries in finance
// queries, regardless of where the server runs.
var jakartaLocation = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		return time.FixedZone("WIB", 7*60*60)
	}
	return loc
}()

var indonesianMonths = []string{
	"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember",
}

var indonesianMonthsShort = []string{
	"Jan", "Feb", "Mar", "Apr", "Mei", "Jun",
	"Jul", "Agu", "Sep", "Okt", "Nov", "Des",
}

// formatRupiah renders an amount as Indonesian Rupiah with thousand
// separators, e.g. Rp 1.500.000. Fractional cents, when present, use a comma.
func formatRupiah(amount float64) string {
	cents := int64(math.Round(amount * 100))
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}

	whole := fmt.Sprintf("%d", cents/100)
	var grouped strings.Builder
	for i, digit := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			grouped.WriteByte('.')
		}
		grouped.WriteRune(digit)
	}

	if frac := cents % 100; frac > 0 {
		return fmt.Sprintf("%sRp %s,%02d", sign, grouped.String(), frac)
	}
	return sign + "Rp " + grouped.String()
}

// formatSignedRupiah renders a transaction amount with its direction sign,
// e.g. -Rp 30.000 for an expense and +Rp 5.000.000 for income.
func formatSignedRupiah(amount float64, txType string) string {
	if txType == string(models.TransactionTypeExpense) {
		return "-" + formatRupiah(math.Abs(amount))
	}
	return "+" + formatRupiah(math.Abs(amount))
}

// periodRange returns the [start, end) range for a query period in
// Asia/Jakarta plus an Indonesian label such as "bulan ini (Desember 2026)".
// Unknown or empty periods fall back to this_month.
func periodRange(period string, now time.Time) (start, end time.Time, label string) {
	local := now.In(jakartaLocation)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, jakartaLocation)
	monthStart := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, jakartaLocation)

	switch strings.ToLower(strings.TrimSpace(period)) {
	case "today":
		return dayStart, dayStart.AddDate(0, 0, 1),
			fmt.Sprintf("hari ini (%d %s %d)", local.Day(), indonesianMonths[local.Month()-1], local.Year())
	case "last_month":
		start = monthStart.AddDate(0, -1, 0)
		return start, monthStart,
			fmt.Sprintf("bulan lalu (%s %d)", indonesianMonths[start.Month()-1], start.Year())
	default: // this_month
		return monthStart, monthStart.AddDate(0, 1, 0),
			fmt.Sprintf("bulan ini (%s %d)", indonesianMonths[local.Month()-1], local.Year())
	}
}

// formatTxDate renders a transaction timestamp in Asia/Jakarta, e.g.
// "24 Des 2026 14.30 WIB".
func formatTxDate(t time.Time) string {
	local := t.In(jakartaLocation)
	return fmt.Sprintf("%d %s %d %02d.%02d WIB",
		local.Day(), indonesianMonthsShort[local.Month()-1], local.Year(), local.Hour(), local.Minute())
}

// isTransferCategory reports whether a category name marks one side of a
// transfer/top-up between the user's own wallets.
func isTransferCategory(name string) bool {
	normalized := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.ToLower(strings.TrimSpace(name)))
	return normalized == "transfer" || normalized == "topup"
}

// reversalBalance computes a wallet balance after cancelling a transaction:
// cancelling an expense refunds the wallet, cancelling income takes the money
// back and is refused when the balance no longer covers it.
func reversalBalance(balance, amount float64, txType string) (float64, error) {
	switch txType {
	case string(models.TransactionTypeExpense):
		return balance + amount, nil
	case string(models.TransactionTypeIncome):
		if balance < amount {
			return 0, ErrCancelInsufficientBalance
		}
		return balance - amount, nil
	default:
		return 0, fmt.Errorf("invalid transaction type: %s", txType)
	}
}

// clampRecentLimit bounds recent_transactions results: default 5, max 10.
func clampRecentLimit(limit int) int {
	if limit <= 0 {
		return 5
	}
	if limit > 10 {
		return 10
	}
	return limit
}

// dedupeNames removes case-insensitive duplicates, preserving first-seen order
// and spelling.
func dedupeNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	result := make([]string, 0, len(names))
	for _, name := range names {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, name)
	}
	return result
}

const historySelect = "transactions.id AS id, transactions.wallet_id AS wallet_id, wallets.name AS wallet_name, " +
	"transactions.category_id AS category_id, COALESCE(categories.name, '') AS category_name, " +
	"transactions.amount AS amount, transactions.type AS type, transactions.description AS description, " +
	"transactions.created_at AS created_at"

// historyBaseQuery selects the user's own transactions (ownership via the
// wallet) with wallet/category names resolved.
func (s *transactionService) historyBaseQuery(userID uint) *gorm.DB {
	return s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Joins("LEFT JOIN categories ON categories.id = transactions.category_id").
		Where("wallets.user_id = ?", userID)
}

// ListTransactions returns one page of the user's transaction history, newest
// first. Limit/offset are validated by the controller.
func (s *transactionService) ListTransactions(userID uint, limit, offset int) (*models.TransactionListResponse, error) {
	var total int64
	if err := s.historyBaseQuery(userID).Count(&total).Error; err != nil {
		return nil, fmt.Errorf("failed to count transactions: %w", err)
	}

	items := make([]models.TransactionListItem, 0)
	if err := s.historyBaseQuery(userID).
		Select(historySelect).
		Order("transactions.created_at DESC, transactions.id DESC").
		Limit(limit).Offset(offset).
		Scan(&items).Error; err != nil {
		return nil, fmt.Errorf("failed to list transactions: %w", err)
	}

	return &models.TransactionListResponse{
		Data:   items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

func (s *transactionService) recentTransactions(userID uint, limit int) ([]models.TransactionListItem, error) {
	items := make([]models.TransactionListItem, 0)
	err := s.historyBaseQuery(userID).
		Select(historySelect).
		Order("transactions.created_at DESC, transactions.id DESC").
		Limit(limit).
		Scan(&items).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list recent transactions: %w", err)
	}
	return items, nil
}

// sumTransactionsByType totals the user's transactions of one type in [start, end).
func (s *transactionService) sumTransactionsByType(userID uint, txType string, start, end time.Time) (float64, error) {
	var total float64
	err := s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Where("wallets.user_id = ? AND transactions.type = ? AND transactions.created_at >= ? AND transactions.created_at < ?",
			userID, txType, start, end).
		Select("COALESCE(SUM(transactions.amount), 0)").Scan(&total).Error
	if err != nil {
		return 0, fmt.Errorf("failed to sum %s transactions: %w", txType, err)
	}
	return total, nil
}

// sumCategoryExpense totals expenses in a category (matched by name, so
// duplicate global/user categories with the same name are combined).
func (s *transactionService) sumCategoryExpense(userID uint, categoryName string, start, end time.Time) (float64, error) {
	var total float64
	err := s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Joins("JOIN categories ON categories.id = transactions.category_id").
		Where("wallets.user_id = ? AND transactions.type = ? AND LOWER(categories.name) = LOWER(?) AND transactions.created_at >= ? AND transactions.created_at < ?",
			userID, string(models.TransactionTypeExpense), categoryName, start, end).
		Select("COALESCE(SUM(transactions.amount), 0)").Scan(&total).Error
	if err != nil {
		return 0, fmt.Errorf("failed to sum category expense: %w", err)
	}
	return total, nil
}

func (s *transactionService) findCategoriesByName(userID uint, name string) ([]models.Category, error) {
	var categories []models.Category
	err := s.db.Where("(user_id IS NULL OR user_id = ?) AND LOWER(name) = LOWER(?)", userID, name).
		Find(&categories).Error
	if err != nil {
		return nil, fmt.Errorf("failed to find category: %w", err)
	}
	return categories, nil
}

func (s *transactionService) availableWalletNames(userID uint) ([]string, error) {
	wallets, err := s.walletRepo.FindAll(userID)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(wallets))
	for _, wallet := range wallets {
		names = append(names, wallet.Name)
	}
	return dedupeNames(names), nil
}

func (s *transactionService) availableCategoryNames(userID uint) ([]string, error) {
	categories, err := s.categoryRepo.FindAll(userID)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(categories))
	for _, category := range categories {
		names = append(names, category.Name)
	}
	names = dedupeNames(names)
	sort.Strings(names)
	return names, nil
}

func joinNamesOrNone(names []string) string {
	if len(names) == 0 {
		return "(belum ada)"
	}
	return strings.Join(names, ", ")
}

func (s *transactionService) walletNotFoundMessage(userID uint, name string) (string, error) {
	names, err := s.availableWalletNames(userID)
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return fmt.Sprintf("Wallet %q tidak ditemukan. Kamu belum punya wallet; buat dulu misalnya dengan menulis 'Buat wallet %s 0'.", name, name), nil
	}
	return fmt.Sprintf("Wallet %q tidak ditemukan. Wallet kamu: %s.", name, joinNamesOrNone(names)), nil
}

func (s *transactionService) categoryNotFoundMessage(userID uint, name string) (string, error) {
	names, err := s.availableCategoryNames(userID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Kategori %q tidak ditemukan. Kategori yang tersedia: %s.", name, joinNamesOrNone(names)), nil
}

func (s *transactionService) listWalletsMessage(userID uint) (string, error) {
	wallets, err := s.walletRepo.FindAll(userID)
	if err != nil {
		return "", err
	}
	if len(wallets) == 0 {
		return "Kamu belum punya wallet. Buat dulu misalnya dengan menulis 'Buat wallet GoPay 0'.", nil
	}
	lines := make([]string, 0, len(wallets)+1)
	var total float64
	for _, wallet := range wallets {
		lines = append(lines, fmt.Sprintf("- %s: %s", wallet.Name, formatRupiah(wallet.Balance)))
		total += wallet.Balance
	}
	lines = append(lines, fmt.Sprintf("Total saldo semua wallet: %s.", formatRupiah(total)))
	return "Wallet kamu:\n" + strings.Join(lines, "\n"), nil
}

// handleFinanceQuery answers a query_finance intent from the database. The
// returned message is composed here from real data; the AI never supplies
// figures. success is false only for an unrecognised query kind.
func (s *transactionService) handleFinanceQuery(userID uint, query *models.FinanceQuery) (message string, success bool, err error) {
	if query == nil {
		return "Maaf, saya belum bisa menjawab pertanyaan itu. Coba tanya misalnya 'saldo GoPay berapa?' atau 'pengeluaran bulan ini berapa?', atau kirim /help.", false, nil
	}

	kind := strings.ToLower(strings.TrimSpace(query.Kind))
	now := time.Now()

	switch kind {
	case "wallet_balance":
		name := strings.TrimSpace(query.Wallet)
		if name == "" {
			msg, err := s.listWalletsMessage(userID)
			return msg, true, err
		}
		wallet, err := s.walletRepo.FindByName(name, userID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				msg, msgErr := s.walletNotFoundMessage(userID, name)
				return msg, true, msgErr
			}
			return "", false, fmt.Errorf("failed to find wallet: %w", err)
		}
		return fmt.Sprintf("Saldo %s kamu sekarang %s.", wallet.Name, formatRupiah(wallet.Balance)), true, nil

	case "total_balance":
		wallets, err := s.walletRepo.FindAll(userID)
		if err != nil {
			return "", false, err
		}
		if len(wallets) == 0 {
			return "Kamu belum punya wallet, jadi total saldonya masih Rp 0. Buat dulu misalnya dengan menulis 'Buat wallet GoPay 0'.", true, nil
		}
		var total float64
		for _, wallet := range wallets {
			total += wallet.Balance
		}
		return fmt.Sprintf("Total saldo semua wallet kamu %s dari %d wallet.", formatRupiah(total), len(wallets)), true, nil

	case "list_wallets":
		msg, err := s.listWalletsMessage(userID)
		return msg, true, err

	case "list_categories":
		categories, err := s.categoryRepo.FindAll(userID)
		if err != nil {
			return "", false, err
		}
		if len(categories) == 0 {
			return "Belum ada kategori yang tersedia.", true, nil
		}
		seen := make(map[string]bool)
		lines := make([]string, 0, len(categories))
		for _, category := range categories {
			key := strings.ToLower(category.Name) + "|" + category.Type
			if seen[key] {
				continue
			}
			seen[key] = true
			typeLabel := "pengeluaran"
			if category.Type == string(models.TransactionTypeIncome) {
				typeLabel = "pemasukan"
			}
			lines = append(lines, fmt.Sprintf("- %s (%s)", category.Name, typeLabel))
		}
		sort.Strings(lines)
		return "Kategori yang tersedia:\n" + strings.Join(lines, "\n"), true, nil

	case "monthly_income", "monthly_expense", "today_expense":
		period := query.Period
		txType := string(models.TransactionTypeExpense)
		word := "pengeluaran"
		if kind == "monthly_income" {
			txType = string(models.TransactionTypeIncome)
			word = "pemasukan"
		}
		if kind == "today_expense" {
			period = "today"
		}
		start, end, label := periodRange(period, now)
		total, err := s.sumTransactionsByType(userID, txType, start, end)
		if err != nil {
			return "", false, err
		}
		return fmt.Sprintf("Total %s %s sebesar %s.", word, label, formatRupiah(total)), true, nil

	case "category_expense", "budget_remaining":
		name := strings.TrimSpace(query.Category)
		if name == "" {
			names, err := s.availableCategoryNames(userID)
			if err != nil {
				return "", false, err
			}
			return fmt.Sprintf("Kategori apa yang mau dicek? Kategori yang tersedia: %s.", joinNamesOrNone(names)), true, nil
		}
		categories, err := s.findCategoriesByName(userID, name)
		if err != nil {
			return "", false, err
		}
		if len(categories) == 0 {
			msg, msgErr := s.categoryNotFoundMessage(userID, name)
			return msg, true, msgErr
		}
		canonicalName := categories[0].Name
		start, end, label := periodRange(query.Period, now)
		spent, err := s.sumCategoryExpense(userID, canonicalName, start, end)
		if err != nil {
			return "", false, err
		}
		if kind == "category_expense" {
			return fmt.Sprintf("Total pengeluaran kategori %s %s sebesar %s.", canonicalName, label, formatRupiah(spent)), true, nil
		}

		var budget float64
		for _, category := range categories {
			if category.BudgetLimit > budget {
				budget = category.BudgetLimit
			}
		}
		if budget <= 0 {
			return fmt.Sprintf("Kategori %s belum punya batas budget, jadi sisa budgetnya belum bisa dihitung. Pengeluaran %s %s sebesar %s.",
				canonicalName, canonicalName, label, formatRupiah(spent)), true, nil
		}
		remaining := budget - spent
		if remaining < 0 {
			return fmt.Sprintf("Budget %s %s sudah lewat %s dari batas %s (pengeluaran %s).",
				canonicalName, label, formatRupiah(-remaining), formatRupiah(budget), formatRupiah(spent)), true, nil
		}
		return fmt.Sprintf("Sisa budget %s %s %s dari batas %s (sudah terpakai %s).",
			canonicalName, label, formatRupiah(remaining), formatRupiah(budget), formatRupiah(spent)), true, nil

	case "top_expense_category":
		start, end, label := periodRange(query.Period, now)
		var rows []struct {
			Name  string
			Total float64
		}
		err := s.db.Table("transactions").
			Select("MAX(categories.name) AS name, COALESCE(SUM(transactions.amount), 0) AS total").
			Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
			Joins("JOIN categories ON categories.id = transactions.category_id").
			Where("wallets.user_id = ? AND transactions.type = ? AND transactions.created_at >= ? AND transactions.created_at < ?",
				userID, string(models.TransactionTypeExpense), start, end).
			Group("LOWER(categories.name)").
			Order("total DESC").
			Limit(1).
			Scan(&rows).Error
		if err != nil {
			return "", false, fmt.Errorf("failed to query top expense category: %w", err)
		}
		if len(rows) == 0 || rows[0].Total <= 0 {
			return fmt.Sprintf("Belum ada pengeluaran tercatat %s, jadi belum ada kategori pengeluaran terbesar.", label), true, nil
		}
		return fmt.Sprintf("Kategori pengeluaran terbesar %s adalah %s sebesar %s.", label, rows[0].Name, formatRupiah(rows[0].Total)), true, nil

	case "recent_transactions":
		items, err := s.recentTransactions(userID, clampRecentLimit(query.Limit))
		if err != nil {
			return "", false, err
		}
		if len(items) == 0 {
			return "Belum ada transaksi tercatat.", true, nil
		}
		lines := make([]string, 0, len(items)+1)
		lines = append(lines, "Transaksi terakhir kamu:")
		for i, item := range items {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, describeTransaction(item)))
		}
		return strings.Join(lines, "\n"), true, nil

	default:
		return "Maaf, saya belum bisa menjawab pertanyaan itu. Coba tanya misalnya 'saldo GoPay berapa?' atau 'pengeluaran bulan ini berapa?', atau kirim /help.", false, nil
	}
}

// describeTransaction renders one history row for chat, e.g.
// "24 Des 2026 14.30 WIB - Beli bakso (Makanan) · GoPay · -Rp 30.000".
func describeTransaction(item models.TransactionListItem) string {
	return fmt.Sprintf("%s - %s · %s · %s",
		formatTxDate(item.CreatedAt), transactionLabel(item), item.WalletName, formatSignedRupiah(item.Amount, item.Type))
}
