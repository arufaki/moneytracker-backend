package models

// ChatHistoryItem is one earlier message in the chat conversation, sent by
// the client so follow-up questions ("apa aja itu?") can be classified in
// context. History is untrusted classification context only: it never
// authorises a mutation, which always needs an explicit command in the
// latest message. The service keeps at most the last 10 items, whitelists
// the role to "user"/"assistant", and truncates content to 500 runes.
type ChatHistoryItem struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatRequest struct {
	Message string            `json:"message" binding:"required,max=500"`
	History []ChatHistoryItem `json:"history,omitempty"`
}

type ChatResponse struct {
	Success       bool           `json:"success"`
	Message       string         `json:"message"`
	Transaction   *Transaction   `json:"transaction,omitempty"`
	Transactions  []*Transaction `json:"transactions,omitempty"`
	UpdatedWallet *Wallet        `json:"updated_wallet,omitempty"`
	ParsedIntent  *ParsedIntent  `json:"parsed_intent,omitempty"`
}
