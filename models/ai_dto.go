package models

type TransactionType string

const (
	TransactionTypeIncome  TransactionType = "income"
	TransactionTypeExpense TransactionType = "expense"
)

type ActionType string

const (
	ActionAddTransaction ActionType = "add_transaction"
	ActionSetBalance     ActionType = "set_balance"
	ActionCreateWallet   ActionType = "create_wallet"
	ActionDeleteWallet   ActionType = "delete_wallet"
	// ActionCorrectTransaction fixes an already-recorded transaction
	// (amount, and optionally description/category/wallet). Target
	// names the transaction to fix; Amount is the new amount.
	ActionCorrectTransaction ActionType = "correct_transaction"
)

type IntentType string

const (
	IntentRecordTransaction  IntentType = "record_transaction"
	IntentManageWallet       IntentType = "manage_wallet"
	IntentQueryFinance       IntentType = "query_finance"
	IntentCancelTransaction  IntentType = "cancel_transaction"
	IntentCorrectTransaction IntentType = "correct_transaction"
	IntentUnknown            IntentType = "unknown"
	IntentConversation       IntentType = "conversation"
)

// FinanceQuery describes a read-only question about the user's recorded
// finances. The AI only classifies the question; the backend answers it from
// the database so figures are never invented by the model. Every field is
// validated against a whitelist in the service layer before use.
//
// Kind is one of: wallet_balance, total_balance, list_wallets,
// list_categories, monthly_income, monthly_expense, category_expense,
// top_expense_category, budget_remaining, recent_transactions, today_expense,
// transaction_list, period_summary, extremes, wallet_arithmetic,
// income_vs_expense, compare_periods.
// Period is one of: today, yesterday, this_week, last_week, this_month,
// last_month, a specific month "YYYY-MM", or a specific date "YYYY-MM-DD"
// (empty means this_month). Date ("YYYY-MM-DD") is an alias for a specific
// day and wins over Period when both are set.
// Type optionally filters transaction queries: "expense" or "income"
// (empty means expense for period_summary/extremes/compare_periods, and
// both types for transaction_list).
// Wallets names the wallets for wallet_arithmetic; Operation is one of
// sum (default), difference, largest, smallest.
// ExcludeTransfers: nil (unset) means the chat default — transfers/top-ups
// between the user's own wallets are NOT counted as real income/expense.
// Only an explicit false (the user asked to include transfers) counts them.
type FinanceQuery struct {
	Kind             string   `json:"kind"`
	Wallet           string   `json:"wallet,omitempty"`
	Wallets          []string `json:"wallets,omitempty"`
	Category         string   `json:"category,omitempty"`
	Period           string   `json:"period,omitempty"`
	Date             string   `json:"date,omitempty"`
	Type             string   `json:"type,omitempty"`
	Operation        string   `json:"operation,omitempty"`
	ExcludeTransfers *bool    `json:"exclude_transfers,omitempty"`
	Limit            int      `json:"limit,omitempty"`
}

type ParsedAction struct {
	Action      ActionType      `json:"action"`
	Amount      float64         `json:"amount,omitempty"`
	Balance     float64         `json:"balance,omitempty"`
	Type        TransactionType `json:"type,omitempty"`
	Category    string          `json:"category,omitempty"`
	Wallet      string          `json:"wallet,omitempty"`
	Description string          `json:"description,omitempty"`
	// Target identifies the recorded transaction a correction refers
	// to, by words from its description (e.g. "matrai"). Empty means
	// the most recent transaction. Only for correct_transaction;
	// Description then optionally carries the replacement description.
	Target string `json:"target,omitempty"`
}

type ParsedIntent struct {
	Intent  IntentType     `json:"intent"`
	Actions []ParsedAction `json:"actions"`
	Reply   string         `json:"reply,omitempty"`
	Query   *FinanceQuery  `json:"query,omitempty"`
}
