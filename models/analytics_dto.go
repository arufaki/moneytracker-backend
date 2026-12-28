package models

type CategoryBreakdown struct {
	CategoryName string  `json:"category_name"`
	Total        float64 `json:"total"`
	Percentage   float64 `json:"percentage"`
	BudgetLimit  float64 `json:"budget_limit"`
	IsOverBudget bool    `json:"is_over_budget"`
}

// DailyExpense is one day's real spending total (transfers/top-ups
// between the user's own wallets excluded), date in Asia/Jakarta.
type DailyExpense struct {
	Date  string  `json:"date"` // YYYY-MM-DD
	Total float64 `json:"total"`
}

type MonthlySummary struct {
	Month      int                 `json:"month"`
	Year       int                 `json:"year"`
	Income     float64             `json:"income"`
	Expense    float64             `json:"expense"`
	NetBalance float64             `json:"net_balance"`
	Breakdown  []CategoryBreakdown `json:"breakdown"`
	// FirstTransactionMonth is the month ("YYYY-MM", Asia/Jakarta) of the
	// user's earliest recorded transaction, or null when they have none.
	// The frontend uses it to bound month navigation.
	FirstTransactionMonth *string `json:"first_transaction_month"`
	// DailyExpenses holds 14 days of spending ending at the selected
	// month's last day, or today (Asia/Jakarta) for the current month,
	// oldest first, zero-filled. Transfers/top-ups are excluded.
	DailyExpenses []DailyExpense `json:"daily_expenses"`
}
