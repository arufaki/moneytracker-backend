package services

import (
	"errors"
	"fmt"
	"math"
	"regexp"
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

// sumCategoryExpense totals expenses in a category (matched by name, so
// duplicate global/user categories with the same name are combined).
func (s *transactionService) sumCategoryExpense(userID uint, categoryName string, start, end time.Time, excludeTransfer bool) (float64, error) {
	var total float64
	q := s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Joins("JOIN categories ON categories.id = transactions.category_id").
		Where("wallets.user_id = ? AND transactions.type = ? AND LOWER(categories.name) = LOWER(?) AND transactions.created_at >= ? AND transactions.created_at < ?",
			userID, string(models.TransactionTypeExpense), categoryName, start, end)
	if excludeTransfer {
		q = q.Where(excludeTransferSQL)
	}
	err := q.Select("COALESCE(SUM(transactions.amount), 0)").Scan(&total).Error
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

// periodInfo is a resolved query period in Asia/Jakarta: [start, end) plus
// the equivalent previous period (for compare_periods) and Indonesian labels.
type periodInfo struct {
	start, end         time.Time
	prevStart, prevEnd time.Time
	label, prevLabel   string
}

var (
	periodMonthPattern = regexp.MustCompile(`^\d{4}-\d{2}$`)
	periodDatePattern  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

func monthLabel(t time.Time) string {
	return fmt.Sprintf("%s %d", indonesianMonths[t.Month()-1], t.Year())
}

func dateLabel(t time.Time) string {
	return fmt.Sprintf("%d %s %d", t.Day(), indonesianMonths[t.Month()-1], t.Year())
}

// parsePeriod resolves a FinanceQuery period strictly: today, yesterday,
// this_week, last_week, this_month, last_month, "YYYY-MM", or "YYYY-MM-DD"
// (the date field is an alias for a specific day and wins over period).
// Empty means this_month. Anything else is rejected (ok=false) instead of
// silently falling back, so a malformed or injected period cannot quietly
// answer a different question than the one asked.
func parsePeriod(period, date string, now time.Time) (periodInfo, bool) {
	local := now.In(jakartaLocation)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, jakartaLocation)
	monthStart := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, jakartaLocation)

	value := strings.ToLower(strings.TrimSpace(period))
	if strings.TrimSpace(date) != "" {
		value = strings.TrimSpace(date)
	}

	day := func(start time.Time, label, prevLabel string) periodInfo {
		return periodInfo{
			start: start, end: start.AddDate(0, 0, 1),
			prevStart: start.AddDate(0, 0, -1), prevEnd: start,
			label: label, prevLabel: prevLabel,
		}
	}
	month := func(start time.Time, label, prevLabel string) periodInfo {
		return periodInfo{
			start: start, end: start.AddDate(0, 1, 0),
			prevStart: start.AddDate(0, -1, 0), prevEnd: start,
			label: label, prevLabel: prevLabel,
		}
	}
	weekLabel := func(monday time.Time) string {
		sunday := monday.AddDate(0, 0, 6)
		return fmt.Sprintf("%d %s – %d %s %d",
			monday.Day(), indonesianMonthsShort[monday.Month()-1],
			sunday.Day(), indonesianMonthsShort[sunday.Month()-1], sunday.Year())
	}

	switch value {
	case "", "this_month":
		prev := monthStart.AddDate(0, -1, 0)
		return month(monthStart,
			"bulan ini ("+monthLabel(local)+")",
			"bulan lalu ("+monthLabel(prev)+")"), true
	case "last_month":
		start := monthStart.AddDate(0, -1, 0)
		return month(start,
			"bulan lalu ("+monthLabel(start)+")",
			monthLabel(start.AddDate(0, -1, 0))), true
	case "today":
		return day(dayStart,
			"hari ini ("+dateLabel(local)+")",
			"kemarin ("+dateLabel(dayStart.AddDate(0, 0, -1))+")"), true
	case "yesterday":
		start := dayStart.AddDate(0, 0, -1)
		return day(start,
			"kemarin ("+dateLabel(start)+")",
			dateLabel(start.AddDate(0, 0, -1))), true
	case "this_week", "last_week":
		// Weeks run Monday–Sunday.
		monday := dayStart.AddDate(0, 0, -((int(local.Weekday()) + 6) % 7))
		if value == "last_week" {
			monday = monday.AddDate(0, 0, -7)
		}
		label := "minggu ini (" + weekLabel(monday) + ")"
		prevLabel := "minggu lalu (" + weekLabel(monday.AddDate(0, 0, -7)) + ")"
		if value == "last_week" {
			label = "minggu lalu (" + weekLabel(monday) + ")"
			prevLabel = weekLabel(monday.AddDate(0, 0, -7))
		}
		return periodInfo{
			start: monday, end: monday.AddDate(0, 0, 7),
			prevStart: monday.AddDate(0, 0, -7), prevEnd: monday,
			label: label, prevLabel: prevLabel,
		}, true
	}

	if periodMonthPattern.MatchString(value) {
		start, err := time.ParseInLocation("2006-01", value, jakartaLocation)
		if err != nil || start.Year() < 2000 || start.Year() > 2100 {
			return periodInfo{}, false
		}
		return month(start, monthLabel(start), monthLabel(start.AddDate(0, -1, 0))), true
	}
	if periodDatePattern.MatchString(value) {
		start, err := time.ParseInLocation("2006-01-02", value, jakartaLocation)
		// Format-back equality rejects overflow dates such as 2026-02-30
		// on parsers that normalise instead of erroring.
		if err != nil || start.Format("2006-01-02") != value || start.Year() < 2000 || start.Year() > 2100 {
			return periodInfo{}, false
		}
		return day(start, dateLabel(start), dateLabel(start.AddDate(0, 0, -1))), true
	}
	return periodInfo{}, false
}

// periodRange is the legacy wrapper kept for existing callers/tests: unknown
// periods fall back to this_month. New query handling uses parsePeriod and
// rejects unknown periods instead.
func periodRange(period string, now time.Time) (start, end time.Time, label string) {
	info, ok := parsePeriod(period, "", now)
	if !ok {
		info, _ = parsePeriod("this_month", "", now)
	}
	return info.start, info.end, info.label
}

// excludeTransfers resolves the chat default: transfers/top-ups between the
// user's own wallets are not real income/expense, so they are excluded
// unless the user explicitly asked to include them (ExcludeTransfers=false).
// Asking about the Transfer category itself also counts them.
func excludeTransfers(query *models.FinanceQuery, categoryName string) bool {
	if query.ExcludeTransfers != nil {
		return *query.ExcludeTransfers
	}
	return !isTransferCategory(categoryName)
}

func transferNote(excluded bool) string {
	if excluded {
		return "tidak termasuk transfer/top up antar wallet"
	}
	return "termasuk transfer/top up antar wallet"
}

// excludeTransferSQL mirrors isTransferCategory in SQL (normalised category
// name is "transfer" or "topup"). Requires the categories LEFT JOIN from
// historyBaseQuery.
const excludeTransferSQL = "LOWER(REPLACE(REPLACE(REPLACE(COALESCE(categories.name, ''), ' ', ''), '-', ''), '_', '')) NOT IN ('transfer', 'topup')"

var financeQueryKinds = map[string]bool{
	"wallet_balance": true, "total_balance": true, "list_wallets": true,
	"list_categories": true, "monthly_income": true, "monthly_expense": true,
	"category_expense": true, "top_expense_category": true,
	"budget_remaining": true, "recent_transactions": true, "today_expense": true,
	"transaction_list": true, "period_summary": true, "extremes": true,
	"wallet_arithmetic": true, "income_vs_expense": true, "compare_periods": true,
}

const maxQueryWallets = 20

// validateFinanceQuery checks the AI-supplied query structure against the
// whitelist before any of it reaches the database. Period format itself is
// validated by parsePeriod where a period is used.
func validateFinanceQuery(query *models.FinanceQuery) bool {
	if query == nil || !financeQueryKinds[strings.ToLower(strings.TrimSpace(query.Kind))] {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(query.Type)) {
	case "", string(models.TransactionTypeExpense), string(models.TransactionTypeIncome):
	default:
		return false
	}
	switch strings.ToLower(strings.TrimSpace(query.Operation)) {
	case "", "sum", "difference", "largest", "smallest":
	default:
		return false
	}
	if len(query.Wallets) > maxQueryWallets {
		return false
	}
	for _, name := range append([]string{query.Wallet, query.Category}, query.Wallets...) {
		if len([]rune(name)) > maxNameRunes {
			return false
		}
	}
	return true
}

// txFilter is the validated filter set shared by the period query kinds.
type txFilter struct {
	txType           string // "", expense, or income
	wallet           string // canonical wallet name, "" = all
	category         string // canonical category name, "" = all
	excludeTransfers bool
}

func (f txFilter) describe() string {
	var parts []string
	if f.wallet != "" {
		parts = append(parts, "di wallet "+f.wallet)
	}
	if f.category != "" {
		parts = append(parts, "kategori "+f.category)
	}
	if len(parts) == 0 {
		return ""
	}
	return " " + strings.Join(parts, " ")
}

func typeWord(txType string) string {
	if txType == string(models.TransactionTypeIncome) {
		return "pemasukan"
	}
	return "pengeluaran"
}

// filteredTxQuery builds the user's transactions in [start, end) matching f.
// Ownership is via the wallet join in historyBaseQuery; all values are bound
// parameters.
func (s *transactionService) filteredTxQuery(userID uint, start, end time.Time, f txFilter) *gorm.DB {
	q := s.historyBaseQuery(userID).
		Where("transactions.created_at >= ? AND transactions.created_at < ?", start, end)
	if f.txType != "" {
		q = q.Where("transactions.type = ?", f.txType)
	}
	if f.wallet != "" {
		q = q.Where("LOWER(wallets.name) = LOWER(?)", f.wallet)
	}
	if f.category != "" {
		q = q.Where("LOWER(COALESCE(categories.name, '')) = LOWER(?)", f.category)
	}
	if f.excludeTransfers {
		q = q.Where(excludeTransferSQL)
	}
	return q
}

type txAggregate struct {
	Count int64
	Total float64
}

func (s *transactionService) aggregateTransactions(userID uint, start, end time.Time, f txFilter) (txAggregate, error) {
	var agg txAggregate
	err := s.filteredTxQuery(userID, start, end, f).
		Select("COUNT(*) AS count, COALESCE(SUM(transactions.amount), 0) AS total").
		Scan(&agg).Error
	if err != nil {
		return agg, fmt.Errorf("failed to aggregate transactions: %w", err)
	}
	return agg, nil
}

// topCategory returns the category with the largest total under f, or
// ("", 0) when there is nothing.
func (s *transactionService) topCategory(userID uint, start, end time.Time, f txFilter) (string, float64, error) {
	var rows []struct {
		Name  string
		Total float64
	}
	err := s.filteredTxQuery(userID, start, end, f).
		Select("MAX(categories.name) AS name, COALESCE(SUM(transactions.amount), 0) AS total").
		Where("categories.name IS NOT NULL AND categories.name <> ''").
		Group("LOWER(categories.name)").
		Order("total DESC").
		Limit(1).
		Scan(&rows).Error
	if err != nil {
		return "", 0, fmt.Errorf("failed to query top category: %w", err)
	}
	if len(rows) == 0 || rows[0].Total <= 0 {
		return "", 0, nil
	}
	return rows[0].Name, rows[0].Total, nil
}

// extremeTransaction returns the largest (largest=true) or smallest matching
// transaction, or nil when there is none.
func (s *transactionService) extremeTransaction(userID uint, start, end time.Time, f txFilter, largest bool) (*models.TransactionListItem, error) {
	order := "transactions.amount ASC, transactions.created_at ASC, transactions.id ASC"
	if largest {
		order = "transactions.amount DESC, transactions.created_at ASC, transactions.id ASC"
	}
	items := make([]models.TransactionListItem, 0, 1)
	err := s.filteredTxQuery(userID, start, end, f).
		Select(historySelect).
		Order(order).
		Limit(1).
		Scan(&items).Error
	if err != nil {
		return nil, fmt.Errorf("failed to query extreme transaction: %w", err)
	}
	if len(items) == 0 {
		return nil, nil
	}
	return &items[0], nil
}

// resolveQueryFilters validates the wallet/category filters of a query and
// returns canonical names. A non-empty message means the filter names
// something the user does not have (already worded for the user).
func (s *transactionService) resolveQueryFilters(userID uint, query *models.FinanceQuery) (walletName, categoryName, message string, err error) {
	if name := sanitizeDisplayName(query.Wallet); name != "" {
		wallet, findErr := s.walletRepo.FindByName(name, userID)
		if findErr != nil {
			if errors.Is(findErr, gorm.ErrRecordNotFound) {
				msg, msgErr := s.walletNotFoundMessage(userID, name)
				return "", "", msg, msgErr
			}
			return "", "", "", fmt.Errorf("failed to find wallet: %w", findErr)
		}
		walletName = wallet.Name
	}
	if name := sanitizeDisplayName(query.Category); name != "" {
		categories, findErr := s.findCategoriesByName(userID, name)
		if findErr != nil {
			return "", "", "", findErr
		}
		if len(categories) == 0 {
			msg, msgErr := s.categoryNotFoundMessage(userID, name)
			return "", "", msg, msgErr
		}
		categoryName = categories[0].Name
	}
	return walletName, categoryName, "", nil
}

// queryPeriodAndFilter resolves period + filters for the period query kinds.
// A non-empty message is a user-facing answer (invalid period, unknown
// wallet/category); success=false only for an invalid period.
func (s *transactionService) queryPeriodAndFilter(userID uint, query *models.FinanceQuery, defaultType string) (periodInfo, txFilter, string, bool, error) {
	info, ok := parsePeriod(query.Period, query.Date, time.Now())
	if !ok {
		return periodInfo{}, txFilter{}, "Periode yang diminta tidak saya kenali. Coba sebut misalnya 'hari ini', 'kemarin', 'minggu ini', 'bulan lalu', atau bulan/tanggal tertentu seperti 'November 2026'.", false, nil
	}
	walletName, categoryName, message, err := s.resolveQueryFilters(userID, query)
	if err != nil || message != "" {
		return info, txFilter{}, message, true, err
	}
	txType := strings.ToLower(strings.TrimSpace(query.Type))
	if txType == "" {
		txType = defaultType
	}
	return info, txFilter{
		txType:           txType,
		wallet:           walletName,
		category:         categoryName,
		excludeTransfers: excludeTransfers(query, categoryName),
	}, "", true, nil
}

const maxListRows = 20

func (s *transactionService) transactionListMessage(userID uint, query *models.FinanceQuery) (string, bool, error) {
	info, f, message, success, err := s.queryPeriodAndFilter(userID, query, "")
	if err != nil || message != "" {
		return message, success, err
	}

	agg, err := s.aggregateTransactions(userID, info.start, info.end, f)
	if err != nil {
		return "", false, err
	}
	word := "transaksi"
	if f.txType != "" {
		word = typeWord(f.txType)
	}
	if agg.Count == 0 {
		return fmt.Sprintf("Belum ada %s tercatat %s%s (%s).", word, info.label, f.describe(), transferNote(f.excludeTransfers)), true, nil
	}

	items := make([]models.TransactionListItem, 0, maxListRows)
	if err := s.filteredTxQuery(userID, info.start, info.end, f).
		Select(historySelect).
		Order("transactions.created_at ASC, transactions.id ASC").
		Limit(maxListRows).
		Scan(&items).Error; err != nil {
		return "", false, fmt.Errorf("failed to list transactions: %w", err)
	}

	multiDay := info.end.Sub(info.start) > 24*time.Hour
	lines := []string{fmt.Sprintf("Rincian %s %s%s (%s):", word, info.label, f.describe(), transferNote(f.excludeTransfers))}
	for i, item := range items {
		line := fmt.Sprintf("%d. %s · %s · %s", i+1, transactionLabel(item), item.WalletName, formatSignedRupiah(item.Amount, item.Type))
		if multiDay {
			local := item.CreatedAt.In(jakartaLocation)
			line = fmt.Sprintf("%d. %d %s · %s · %s · %s", i+1, local.Day(), indonesianMonthsShort[local.Month()-1],
				transactionLabel(item), item.WalletName, formatSignedRupiah(item.Amount, item.Type))
		}
		lines = append(lines, line)
	}
	if remaining := agg.Count - int64(len(items)); remaining > 0 {
		lines = append(lines, fmt.Sprintf("…dan %d transaksi lainnya. Lihat lengkapnya di halaman History.", remaining))
	}

	if f.txType != "" {
		lines = append(lines, fmt.Sprintf("Total %s %s: %s dari %d transaksi (%s).",
			word, info.label, formatRupiah(agg.Total), agg.Count, transferNote(f.excludeTransfers)))
	} else {
		// Both types listed: report each total separately, never a mixed sum.
		for _, txType := range []string{string(models.TransactionTypeExpense), string(models.TransactionTypeIncome)} {
			typed := f
			typed.txType = txType
			typedAgg, err := s.aggregateTransactions(userID, info.start, info.end, typed)
			if err != nil {
				return "", false, err
			}
			if typedAgg.Count > 0 {
				lines = append(lines, fmt.Sprintf("Total %s %s: %s dari %d transaksi (%s).",
					typeWord(txType), info.label, formatRupiah(typedAgg.Total), typedAgg.Count, transferNote(f.excludeTransfers)))
			}
		}
	}
	return strings.Join(lines, "\n"), true, nil
}

func describeExtreme(item *models.TransactionListItem) string {
	return fmt.Sprintf("%s · %s · %s · %s",
		transactionLabel(*item), item.WalletName, formatTxDate(item.CreatedAt), formatRupiah(item.Amount))
}

func (s *transactionService) periodSummaryMessage(userID uint, query *models.FinanceQuery) (string, bool, error) {
	info, f, message, success, err := s.queryPeriodAndFilter(userID, query, string(models.TransactionTypeExpense))
	if err != nil || message != "" {
		return message, success, err
	}
	word := typeWord(f.txType)
	agg, err := s.aggregateTransactions(userID, info.start, info.end, f)
	if err != nil {
		return "", false, err
	}
	if agg.Count == 0 {
		return fmt.Sprintf("Belum ada %s tercatat %s%s (%s), jadi belum ada ringkasannya.", word, info.label, f.describe(), transferNote(f.excludeTransfers)), true, nil
	}

	lines := []string{
		fmt.Sprintf("Ringkasan %s %s%s (%s):", word, info.label, f.describe(), transferNote(f.excludeTransfers)),
		fmt.Sprintf("- Total: %s dari %d transaksi", formatRupiah(agg.Total), agg.Count),
		fmt.Sprintf("- Rata-rata per transaksi: %s", formatRupiah(agg.Total/float64(agg.Count))),
	}
	if name, total, err := s.topCategory(userID, info.start, info.end, f); err != nil {
		return "", false, err
	} else if name != "" {
		lines = append(lines, fmt.Sprintf("- Kategori %s terbesar: %s sebesar %s", word, name, formatRupiah(total)))
	}
	largest, err := s.extremeTransaction(userID, info.start, info.end, f, true)
	if err != nil {
		return "", false, err
	}
	smallest, err := s.extremeTransaction(userID, info.start, info.end, f, false)
	if err != nil {
		return "", false, err
	}
	if largest != nil {
		lines = append(lines, "- Transaksi terbesar: "+describeExtreme(largest))
	}
	if smallest != nil && agg.Count > 1 {
		lines = append(lines, "- Transaksi terkecil: "+describeExtreme(smallest))
	}
	return strings.Join(lines, "\n"), true, nil
}

func (s *transactionService) extremesMessage(userID uint, query *models.FinanceQuery) (string, bool, error) {
	info, f, message, success, err := s.queryPeriodAndFilter(userID, query, string(models.TransactionTypeExpense))
	if err != nil || message != "" {
		return message, success, err
	}
	word := typeWord(f.txType)
	agg, err := s.aggregateTransactions(userID, info.start, info.end, f)
	if err != nil {
		return "", false, err
	}
	if agg.Count == 0 {
		return fmt.Sprintf("Belum ada %s tercatat %s%s (%s), jadi belum ada yang terbesar/terkecil.", word, info.label, f.describe(), transferNote(f.excludeTransfers)), true, nil
	}
	largest, err := s.extremeTransaction(userID, info.start, info.end, f, true)
	if err != nil {
		return "", false, err
	}
	if agg.Count == 1 {
		return fmt.Sprintf("Baru ada 1 %s %s%s, jadi terbesar dan terkecilnya sama: %s (%s).",
			word, info.label, f.describe(), describeExtreme(largest), transferNote(f.excludeTransfers)), true, nil
	}
	smallest, err := s.extremeTransaction(userID, info.start, info.end, f, false)
	if err != nil {
		return "", false, err
	}
	capitalised := strings.ToUpper(word[:1]) + word[1:]
	return fmt.Sprintf("%s terbesar %s%s: %s\n%s terkecil %s%s: %s\n(%s.)",
		capitalised, info.label, f.describe(), describeExtreme(largest),
		capitalised, info.label, f.describe(), describeExtreme(smallest),
		strings.ToUpper(transferNote(f.excludeTransfers)[:1])+transferNote(f.excludeTransfers)[1:]), true, nil
}

func (s *transactionService) incomeVsExpenseMessage(userID uint, query *models.FinanceQuery) (string, bool, error) {
	info, f, message, success, err := s.queryPeriodAndFilter(userID, query, "")
	if err != nil || message != "" {
		return message, success, err
	}
	f.txType = string(models.TransactionTypeIncome)
	income, err := s.aggregateTransactions(userID, info.start, info.end, f)
	if err != nil {
		return "", false, err
	}
	f.txType = string(models.TransactionTypeExpense)
	expense, err := s.aggregateTransactions(userID, info.start, info.end, f)
	if err != nil {
		return "", false, err
	}
	diff := income.Total - expense.Total
	diffLine := fmt.Sprintf("- Selisih: %s (seimbang)", formatRupiah(0))
	if diff > 0 {
		diffLine = fmt.Sprintf("- Selisih: surplus %s", formatRupiah(diff))
	} else if diff < 0 {
		diffLine = fmt.Sprintf("- Selisih: defisit %s", formatRupiah(-diff))
	}
	return strings.Join([]string{
		fmt.Sprintf("Pemasukan vs pengeluaran %s%s (%s):", info.label, f.describe(), transferNote(f.excludeTransfers)),
		fmt.Sprintf("- Pemasukan: %s dari %d transaksi", formatRupiah(income.Total), income.Count),
		fmt.Sprintf("- Pengeluaran: %s dari %d transaksi", formatRupiah(expense.Total), expense.Count),
		diffLine,
	}, "\n"), true, nil
}

func (s *transactionService) comparePeriodsMessage(userID uint, query *models.FinanceQuery) (string, bool, error) {
	info, f, message, success, err := s.queryPeriodAndFilter(userID, query, string(models.TransactionTypeExpense))
	if err != nil || message != "" {
		return message, success, err
	}
	word := typeWord(f.txType)
	current, err := s.aggregateTransactions(userID, info.start, info.end, f)
	if err != nil {
		return "", false, err
	}
	previous, err := s.aggregateTransactions(userID, info.prevStart, info.prevEnd, f)
	if err != nil {
		return "", false, err
	}
	capitalised := strings.ToUpper(word[:1]) + word[1:]
	base := fmt.Sprintf("%s %s%s sebesar %s, sedangkan %s sebesar %s (%s).",
		capitalised, info.label, f.describe(), formatRupiah(current.Total),
		info.prevLabel, formatRupiah(previous.Total), transferNote(f.excludeTransfers))
	diff := current.Total - previous.Total
	switch {
	case diff == 0:
		return base + " Jadi sama besar, tidak ada selisih.", true, nil
	case previous.Total == 0:
		return base + fmt.Sprintf(" Periode sebelumnya belum ada %s tercatat, jadi selisihnya %s.", word, formatRupiah(math.Abs(diff))), true, nil
	default:
		direction, change := "lebih besar", "naik"
		if diff < 0 {
			direction, change = "lebih kecil", "turun"
		}
		pct := strings.Replace(fmt.Sprintf("%.1f", math.Abs(diff)/previous.Total*100), ".", ",", 1)
		return base + fmt.Sprintf(" Selisihnya %s %s (%s %s%%).", formatRupiah(math.Abs(diff)), direction, change, pct), true, nil
	}
}

// walletArithmeticMessage answers sum/difference/largest/smallest over the
// user's wallets. Pure over the loaded wallets so it is unit-testable; an
// unknown wallet name is reported with the available names, never guessed.
func walletArithmeticMessage(wallets []models.Wallet, names []string, operation string) string {
	available := make([]string, 0, len(wallets))
	byName := make(map[string]models.Wallet, len(wallets))
	for _, wallet := range wallets {
		available = append(available, wallet.Name)
		key := strings.ToLower(strings.TrimSpace(wallet.Name))
		if _, exists := byName[key]; !exists {
			byName[key] = wallet
		}
	}
	available = dedupeNames(available)

	cleaned := make([]string, 0, len(names))
	for _, name := range names {
		if name = sanitizeDisplayName(name); name != "" {
			cleaned = append(cleaned, name)
		}
	}
	cleaned = dedupeNames(cleaned)

	resolve := func() ([]models.Wallet, string) {
		resolved := make([]models.Wallet, 0, len(cleaned))
		for _, name := range cleaned {
			wallet, ok := byName[strings.ToLower(name)]
			if !ok {
				if len(available) == 0 {
					return nil, fmt.Sprintf("Wallet %q tidak ditemukan. Kamu belum punya wallet; buat dulu misalnya dengan menulis 'Buat wallet %s 0'.", name, name)
				}
				return nil, fmt.Sprintf("Wallet %q tidak ditemukan. Wallet kamu: %s.", name, joinNamesOrNone(available))
			}
			resolved = append(resolved, wallet)
		}
		return resolved, ""
	}

	switch operation {
	case "largest", "smallest":
		pool := wallets
		if len(cleaned) > 0 {
			resolved, message := resolve()
			if message != "" {
				return message
			}
			pool = resolved
		}
		if len(pool) == 0 {
			return "Kamu belum punya wallet. Buat dulu misalnya dengan menulis 'Buat wallet GoPay 0'."
		}
		best := pool[0]
		for _, wallet := range pool[1:] {
			if (operation == "largest" && wallet.Balance > best.Balance) ||
				(operation == "smallest" && wallet.Balance < best.Balance) {
				best = wallet
			}
		}
		var tied []string
		for _, wallet := range pool {
			if wallet.Balance == best.Balance {
				tied = append(tied, wallet.Name)
			}
		}
		word := "terbesar"
		if operation == "smallest" {
			word = "terkecil"
		}
		if len(tied) > 1 {
			return fmt.Sprintf("Wallet dengan saldo %s ada %d yang sama besar: %s, masing-masing %s.",
				word, len(tied), strings.Join(tied, ", "), formatRupiah(best.Balance))
		}
		return fmt.Sprintf("Wallet dengan saldo %s adalah %s sebesar %s.", word, best.Name, formatRupiah(best.Balance))

	case "difference":
		if len(cleaned) != 2 {
			return fmt.Sprintf("Sebutkan dua wallet yang mau dibandingkan selisihnya, misalnya 'selisih saldo BCA dan GoPay berapa?'. Wallet kamu: %s.", joinNamesOrNone(available))
		}
		resolved, message := resolve()
		if message != "" {
			return message
		}
		a, b := resolved[0], resolved[1]
		if a.Balance == b.Balance {
			return fmt.Sprintf("Saldo %s dan %s sama besar, masing-masing %s, jadi selisihnya Rp 0.",
				a.Name, b.Name, formatRupiah(a.Balance))
		}
		bigger, smaller := a, b
		if b.Balance > a.Balance {
			bigger, smaller = b, a
		}
		return fmt.Sprintf("Selisih saldo %s (%s) dan %s (%s) adalah %s. Saldo %s lebih besar %s dari %s.",
			a.Name, formatRupiah(a.Balance), b.Name, formatRupiah(b.Balance),
			formatRupiah(bigger.Balance-smaller.Balance), bigger.Name,
			formatRupiah(bigger.Balance-smaller.Balance), smaller.Name)

	default: // sum
		if len(cleaned) == 0 {
			return fmt.Sprintf("Wallet mana saja yang mau dijumlahkan saldonya? Wallet kamu: %s.", joinNamesOrNone(available))
		}
		resolved, message := resolve()
		if message != "" {
			return message
		}
		lines := make([]string, 0, len(resolved)+1)
		var total float64
		names := make([]string, 0, len(resolved))
		for _, wallet := range resolved {
			lines = append(lines, fmt.Sprintf("- %s: %s", wallet.Name, formatRupiah(wallet.Balance)))
			names = append(names, wallet.Name)
			total += wallet.Balance
		}
		lines = append(lines, fmt.Sprintf("Total saldo %s = %s.", strings.Join(names, " + "), formatRupiah(total)))
		return strings.Join(lines, "\n")
	}
}

func (s *transactionService) walletArithmetic(userID uint, query *models.FinanceQuery) (string, bool, error) {
	wallets, err := s.walletRepo.FindAll(userID)
	if err != nil {
		return "", false, err
	}
	names := query.Wallets
	if len(names) == 0 && strings.TrimSpace(query.Wallet) != "" {
		names = []string{query.Wallet}
	}
	operation := strings.ToLower(strings.TrimSpace(query.Operation))
	return walletArithmeticMessage(wallets, names, operation), true, nil
}

// handleFinanceQuery answers a query_finance intent from the database. The
// returned message is composed here from real data; the AI never supplies
// figures. success is false only for an unrecognised/invalid query.
func (s *transactionService) handleFinanceQuery(userID uint, query *models.FinanceQuery) (message string, success bool, err error) {
	if !validateFinanceQuery(query) {
		return "Maaf, saya belum bisa menjawab pertanyaan itu. Coba tanya misalnya 'saldo GoPay berapa?', 'pengeluaran hari ini apa aja?', atau kirim /help.", false, nil
	}

	kind := strings.ToLower(strings.TrimSpace(query.Kind))
	now := time.Now()

	switch kind {
	case "wallet_balance":
		// Several wallets named: that is a sum, answer it as arithmetic.
		if len(query.Wallets) > 1 {
			return s.walletArithmetic(userID, query)
		}
		name := sanitizeDisplayName(query.Wallet)
		if name == "" && len(query.Wallets) == 1 {
			name = sanitizeDisplayName(query.Wallets[0])
		}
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
		if len(query.Wallets) > 0 {
			return s.walletArithmetic(userID, query)
		}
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
		if kind == "monthly_income" {
			txType = string(models.TransactionTypeIncome)
		}
		if kind == "today_expense" && strings.TrimSpace(period) == "" && strings.TrimSpace(query.Date) == "" {
			period = "today"
		}
		info, ok := parsePeriod(period, query.Date, now)
		if !ok {
			return "Periode yang diminta tidak saya kenali. Coba sebut misalnya 'hari ini', 'kemarin', 'minggu ini', 'bulan lalu', atau bulan/tanggal tertentu seperti 'November 2026'.", false, nil
		}
		walletName, categoryName, msg, err := s.resolveQueryFilters(userID, query)
		if err != nil {
			return "", false, err
		}
		if msg != "" {
			return msg, true, nil
		}
		f := txFilter{txType: txType, wallet: walletName, category: categoryName, excludeTransfers: excludeTransfers(query, categoryName)}
		agg, err := s.aggregateTransactions(userID, info.start, info.end, f)
		if err != nil {
			return "", false, err
		}
		return fmt.Sprintf("Total %s %s%s sebesar %s dari %d transaksi (%s).",
			typeWord(txType), info.label, f.describe(), formatRupiah(agg.Total), agg.Count, transferNote(f.excludeTransfers)), true, nil

	case "category_expense", "budget_remaining":
		name := sanitizeDisplayName(query.Category)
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
		info, ok := parsePeriod(query.Period, query.Date, now)
		if !ok {
			return "Periode yang diminta tidak saya kenali. Coba sebut misalnya 'hari ini', 'kemarin', 'minggu ini', 'bulan lalu', atau bulan/tanggal tertentu seperti 'November 2026'.", false, nil
		}
		excluded := excludeTransfers(query, canonicalName)
		spent, err := s.sumCategoryExpense(userID, canonicalName, info.start, info.end, excluded)
		if err != nil {
			return "", false, err
		}
		if kind == "category_expense" {
			return fmt.Sprintf("Total pengeluaran kategori %s %s sebesar %s (%s).", canonicalName, info.label, formatRupiah(spent), transferNote(excluded)), true, nil
		}

		var budget float64
		for _, category := range categories {
			if category.BudgetLimit > budget {
				budget = category.BudgetLimit
			}
		}
		if budget <= 0 {
			return fmt.Sprintf("Kategori %s belum punya batas budget, jadi sisa budgetnya belum bisa dihitung. Pengeluaran %s %s sebesar %s (%s).",
				canonicalName, canonicalName, info.label, formatRupiah(spent), transferNote(excluded)), true, nil
		}
		remaining := budget - spent
		if remaining < 0 {
			return fmt.Sprintf("Budget %s %s sudah lewat %s dari batas %s (pengeluaran %s, %s).",
				canonicalName, info.label, formatRupiah(-remaining), formatRupiah(budget), formatRupiah(spent), transferNote(excluded)), true, nil
		}
		return fmt.Sprintf("Sisa budget %s %s %s dari batas %s (sudah terpakai %s, %s).",
			canonicalName, info.label, formatRupiah(remaining), formatRupiah(budget), formatRupiah(spent), transferNote(excluded)), true, nil

	case "top_expense_category":
		info, f, msg, success, err := s.queryPeriodAndFilter(userID, query, string(models.TransactionTypeExpense))
		if err != nil || msg != "" {
			return msg, success, err
		}
		f.txType = string(models.TransactionTypeExpense)
		name, total, err := s.topCategory(userID, info.start, info.end, f)
		if err != nil {
			return "", false, err
		}
		if name == "" {
			return fmt.Sprintf("Belum ada pengeluaran tercatat %s%s (%s), jadi belum ada kategori pengeluaran terbesar.", info.label, f.describe(), transferNote(f.excludeTransfers)), true, nil
		}
		return fmt.Sprintf("Kategori pengeluaran terbesar %s%s adalah %s sebesar %s (%s).", info.label, f.describe(), name, formatRupiah(total), transferNote(f.excludeTransfers)), true, nil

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

	case "transaction_list":
		return s.transactionListMessage(userID, query)
	case "period_summary":
		return s.periodSummaryMessage(userID, query)
	case "extremes":
		return s.extremesMessage(userID, query)
	case "wallet_arithmetic":
		return s.walletArithmetic(userID, query)
	case "income_vs_expense":
		return s.incomeVsExpenseMessage(userID, query)
	case "compare_periods":
		return s.comparePeriodsMessage(userID, query)

	default:
		return "Maaf, saya belum bisa menjawab pertanyaan itu. Coba tanya misalnya 'saldo GoPay berapa?', 'pengeluaran hari ini apa aja?', atau kirim /help.", false, nil
	}
}

// describeTransaction renders one history row for chat, e.g.
// "24 Des 2026 14.30 WIB - Beli bakso (Makanan) · GoPay · -Rp 30.000".
func describeTransaction(item models.TransactionListItem) string {
	return fmt.Sprintf("%s - %s · %s · %s",
		formatTxDate(item.CreatedAt), transactionLabel(item), item.WalletName, formatSignedRupiah(item.Amount, item.Type))
}
