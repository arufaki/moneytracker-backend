package services

import (
	"fmt"
	"time"

	"money-tracker-ai/models"

	"gorm.io/gorm"
)

type AnalyticsService interface {
	GetMonthlySummary(userID uint, month int, year int) (*models.MonthlySummary, error)
}

type analyticsService struct {
	db *gorm.DB
}

func NewAnalyticsService(db *gorm.DB) AnalyticsService {
	return &analyticsService{db: db}
}

func (s *analyticsService) GetMonthlySummary(userID uint, month int, year int) (*models.MonthlySummary, error) {
	startDate := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
	nextMonthStart := startDate.AddDate(0, 1, 0)

	var income, expense float64
	var netBalance float64

	// Total Income
	if err := s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Where("transactions.type = ? AND transactions.created_at >= ? AND transactions.created_at < ? AND wallets.user_id = ?", "income", startDate, nextMonthStart, userID).
		Select("COALESCE(SUM(transactions.amount), 0)").Scan(&income).Error; err != nil {
		return nil, fmt.Errorf("failed to query income: %w", err)
	}

	// Total Expense
	if err := s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Where("transactions.type = ? AND transactions.created_at >= ? AND transactions.created_at < ? AND wallets.user_id = ?", "expense", startDate, nextMonthStart, userID).
		Select("COALESCE(SUM(transactions.amount), 0)").Scan(&expense).Error; err != nil {
		return nil, fmt.Errorf("failed to query expense: %w", err)
	}

	// Net Balance (from user's wallets)
	if err := s.db.Model(&models.Wallet{}).
		Where("user_id = ?", userID).
		Select("COALESCE(SUM(balance), 0)").Scan(&netBalance).Error; err != nil {
		return nil, fmt.Errorf("failed to query net balance: %w", err)
	}

	// Category Breakdown
	type Result struct {
		CategoryName string
		Total        float64
		BudgetLimit  float64
	}
	var results []Result

	if err := s.db.Table("transactions").
		Select("categories.name as category_name, COALESCE(SUM(transactions.amount), 0) as total, categories.budget_limit as budget_limit").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Joins("LEFT JOIN categories ON categories.id = transactions.category_id").
		Where("transactions.type = ? AND transactions.created_at >= ? AND transactions.created_at < ? AND wallets.user_id = ?", "expense", startDate, nextMonthStart, userID).
		Group("categories.id, categories.name, categories.budget_limit").
		Scan(&results).Error; err != nil {
		return nil, fmt.Errorf("failed to query category breakdown: %w", err)
	}

	breakdown := make([]models.CategoryBreakdown, 0)
	for _, r := range results {
		percentage := 0.0
		if expense > 0 {
			percentage = (r.Total / expense) * 100
		}
		isOverBudget := false
		if r.BudgetLimit > 0 && r.Total > r.BudgetLimit {
			isOverBudget = true
		}
		breakdown = append(breakdown, models.CategoryBreakdown{
			CategoryName: r.CategoryName,
			Total:        r.Total,
			Percentage:   percentage,
			BudgetLimit:  r.BudgetLimit,
			IsOverBudget: isOverBudget,
		})
	}

	// First transaction month (all time, Asia/Jakarta) so the frontend can
	// bound month navigation. Null when the user has no transactions yet.
	// Row().Scan into any: the MIN aggregate is time.Time on Postgres and
	// a string on some other drivers (see firstTransactionMonth).
	var firstTx any
	if err := s.db.Table("transactions").
		Joins("JOIN wallets ON wallets.id = transactions.wallet_id").
		Where("wallets.user_id = ?", userID).
		Select("MIN(transactions.created_at)").Row().Scan(&firstTx); err != nil {
		return nil, fmt.Errorf("failed to query first transaction: %w", err)
	}

	return &models.MonthlySummary{
		Month:                 month,
		Year:                  year,
		Income:                income,
		Expense:               expense,
		NetBalance:            netBalance,
		Breakdown:             breakdown,
		FirstTransactionMonth: firstTransactionMonth(firstTx),
	}, nil
}

// firstTransactionMonth formats the earliest transaction timestamp as
// "YYYY-MM" in Asia/Jakarta, or nil when there is no transaction. The MIN
// aggregate scans as time.Time on Postgres but as a string on some other
// drivers, so both shapes are accepted.
func firstTransactionMonth(first any) *string {
	var t time.Time
	switch v := first.(type) {
	case nil:
		return nil
	case time.Time:
		t = v
	case string:
		parsed, err := parseDBTimestamp(v)
		if err != nil {
			return nil
		}
		t = parsed
	case []byte:
		parsed, err := parseDBTimestamp(string(v))
		if err != nil {
			return nil
		}
		t = parsed
	default:
		return nil
	}
	month := t.In(jakartaLocation).Format("2006-01")
	return &month
}

func parseDBTimestamp(v string) (time.Time, error) {
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognised timestamp %q", v)
}
