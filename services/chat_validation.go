package services

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Validation for AI (Gemini) output. Model output is untrusted input:
// it can be hallucinated or steered by prompt injection (e.g. through
// wallet/category names that are quoted into the prompt). Nothing the
// model returns is executed without passing these checks, and
// destructive actions additionally require the user's own message to
// explicitly ask for them.

const (
	// maxChatActions bounds one chat message's fan-out (multi-transaction
	// messages are legitimate, hundreds of actions are not).
	maxChatActions = 20
	// maxMoneyAmount mirrors numeric(15,2) in the DB schema.
	maxMoneyAmount = 9_999_999_999_999
	maxNameRunes   = 100 // varchar(100) wallet/category/user name columns
	maxReplyRunes  = 2000
)

// validMoneyAmount reports whether v is a usable amount: finite, in
// range, and positive (zero allowed only for balances).
func validMoneyAmount(v float64, allowZero bool) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v > maxMoneyAmount {
		return false
	}
	if allowZero {
		return v >= 0
	}
	return v > 0
}

// sanitizeDisplayName strips control characters (including newlines,
// which could otherwise smuggle fake prompt lines or log lines),
// trims, and caps length to the DB column size.
func sanitizeDisplayName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	return truncateRunes(strings.TrimSpace(cleaned), maxNameRunes)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// explicitDeleteWallet reports whether the user's own message clearly
// asks to delete this wallet: a delete verb plus the wallet's name.
// A delete_wallet action from the model without that is refused, so
// prompt injection or misclassification cannot destroy a wallet (and,
// via FK cascade, its transactions).
func explicitDeleteWallet(userMessage, walletName string) bool {
	msg := strings.ToLower(userMessage)
	name := strings.ToLower(strings.TrimSpace(walletName))
	if name == "" || !strings.Contains(msg, name) {
		return false
	}
	for _, verb := range []string{"hapus", "delete", "remove", "buang", "hilangkan"} {
		if strings.Contains(msg, verb) {
			return true
		}
	}
	return false
}

// explicitCancel reports whether the user's message clearly asks to
// cancel/undo a transaction.
func explicitCancel(userMessage string) bool {
	msg := strings.ToLower(userMessage)
	for _, verb := range []string{"batal", "cancel", "undo", "urung", "hapus transaksi", "salah catat"} {
		if strings.Contains(msg, verb) {
			return true
		}
	}
	return false
}
