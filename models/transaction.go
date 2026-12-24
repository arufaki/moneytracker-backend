package models

import "time"

type Transaction struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	WalletID    uint      `gorm:"not null" json:"wallet_id"`
	Wallet      Wallet    `gorm:"foreignKey:WalletID;constraint:OnDelete:CASCADE;" json:"wallet"`
	CategoryID  uint      `gorm:"not null" json:"category_id"`
	Category    Category  `gorm:"foreignKey:CategoryID;constraint:OnDelete:CASCADE;" json:"category"`
	Amount      float64   `gorm:"type:numeric(15,2);not null" json:"amount"`
	Type        string    `gorm:"type:varchar(20);not null" json:"type"` // 'income' / 'expense'
	Description string    `gorm:"type:text" json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

// TransactionListItem is one row of the transaction history response
// (GET /api/transactions), with wallet/category names resolved.
type TransactionListItem struct {
	ID           uint      `gorm:"column:id" json:"id"`
	WalletID     uint      `gorm:"column:wallet_id" json:"wallet_id"`
	WalletName   string    `gorm:"column:wallet_name" json:"wallet_name"`
	CategoryID   uint      `gorm:"column:category_id" json:"category_id"`
	CategoryName string    `gorm:"column:category_name" json:"category_name"`
	Amount       float64   `gorm:"column:amount" json:"amount"`
	Type         string    `gorm:"column:type" json:"type"`
	Description  string    `gorm:"column:description" json:"description"`
	CreatedAt    time.Time `gorm:"column:created_at" json:"created_at"`
}

// TransactionListResponse is the GET /api/transactions response body.
type TransactionListResponse struct {
	Data   []TransactionListItem `json:"data"`
	Total  int64                 `json:"total"`
	Limit  int                   `json:"limit"`
	Offset int                   `json:"offset"`
}

// CancelTransactionResult is the outcome of cancelling a transaction. A
// transfer/top-up cancels both sides, so the slices hold one or two entries.
// Cancelled carries the removed rows for composing chat messages and is not
// part of the DELETE /api/transactions/:id response body.
type CancelTransactionResult struct {
	CancelledIDs []uint                `json:"cancelled_ids"`
	Wallets      []Wallet              `json:"wallets"`
	Cancelled    []TransactionListItem `json:"-"`
}
