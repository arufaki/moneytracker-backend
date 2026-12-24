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
)

type IntentType string

const (
	IntentRecordTransaction IntentType = "record_transaction"
	IntentManageWallet      IntentType = "manage_wallet"
	IntentQueryFinance      IntentType = "query_finance"
	IntentCancelTransaction IntentType = "cancel_transaction"
	IntentUnknown           IntentType = "unknown"
	IntentConversation      IntentType = "conversation"
)

// FinanceQuery describes a read-only question about the user's recorded
// finances. The AI only classifies the question; the backend answers it from
// the database so figures are never invented by the model.
//
// Kind is one of: wallet_balance, total_balance, list_wallets,
// list_categories, monthly_income, monthly_expense, category_expense,
// top_expense_category, budget_remaining, recent_transactions, today_expense.
// Period is one of: this_month, last_month, today (empty means this_month).
type FinanceQuery struct {
	Kind     string `json:"kind"`
	Wallet   string `json:"wallet,omitempty"`
	Category string `json:"category,omitempty"`
	Period   string `json:"period,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

type ParsedAction struct {
	Action      ActionType      `json:"action"`
	Amount      float64         `json:"amount,omitempty"`
	Balance     float64         `json:"balance,omitempty"`
	Type        TransactionType `json:"type,omitempty"`
	Category    string          `json:"category,omitempty"`
	Wallet      string          `json:"wallet,omitempty"`
	Description string          `json:"description,omitempty"`
}

type ParsedIntent struct {
	Intent  IntentType     `json:"intent"`
	Actions []ParsedAction `json:"actions"`
	Reply   string         `json:"reply,omitempty"`
	Query   *FinanceQuery  `json:"query,omitempty"`
}
