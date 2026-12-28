package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"money-tracker-ai/models"

	"gorm.io/gorm"
)

// Bahasa tampilan/jawaban chat per user: hanya "id" (default) dan
// "en". Tanpa library i18n: template jawaban ditulis dua bahasa di
// titik pakainya lewat displayPrefs.t/f, jadi teks id dan en selalu
// berdampingan dan tidak bisa drift diam-diam.
var ErrInvalidLanguage = errors.New("bahasa tidak didukung")

// NormalizeLanguage: trim + lowercase, lalu whitelist id/en.
func NormalizeLanguage(raw string) (string, bool) {
	lang := strings.ToLower(strings.TrimSpace(raw))
	if lang != "id" && lang != "en" {
		return "", false
	}
	return lang, true
}

// displayPrefs adalah preferensi tampilan user untuk satu jawaban
// chat: bahasa + formatter uang (mata uang tampilan, kurs, pemisah
// angka mengikuti bahasa).
type displayPrefs struct {
	lang string
	mf   moneyFormatter
}

var defaultPrefs = displayPrefs{lang: "id", mf: idrFormatter}

// t memilih teks sesuai bahasa profil.
func (p displayPrefs) t(id, en string) string {
	if p.lang == "en" {
		return en
	}
	return id
}

// f seperti fmt.Sprintf, dengan template dua bahasa.
func (p displayPrefs) f(idFormat, enFormat string, args ...interface{}) string {
	return fmt.Sprintf(p.t(idFormat, enFormat), args...)
}

func (p displayPrefs) money(amountIDR float64) string { return p.mf.format(amountIDR) }

func (p displayPrefs) signedMoney(amountIDR float64, txType string) string {
	return p.mf.signed(amountIDR, txType)
}

// confirmationPrefs: konfirmasi mutasi (catat transaksi, atur saldo,
// batalkan) tetap memakai nominal IDR yang diinput user, hanya bahasa
// dan pemisah angkanya mengikuti profil.
func confirmationPrefs(lang string) displayPrefs {
	return displayPrefs{lang: lang, mf: moneyFormatter{currency: "IDR", rate: 1, lang: lang}}
}

// userPrefs membaca bahasa + mata uang tampilan user. Setiap kegagalan
// (db nil di test, user tidak ditemukan, nilai kosong/invalid) jatuh
// ke default id/IDR.
func (s *transactionService) userPrefs(userID uint) (lang, currency string) {
	lang, currency = "id", "IDR"
	if s.db == nil {
		return lang, currency
	}
	var user models.User
	if err := s.db.Select("currency", "language").First(&user, userID).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("[WARN] gagal membaca preferensi user %d: %v", userID, err)
		}
		return lang, currency
	}
	if v, ok := NormalizeLanguage(user.Language); ok {
		lang = v
	}
	if v, ok := NormalizeCurrency(user.Currency); ok {
		currency = v
	}
	return lang, currency
}

// displayPrefsFor menentukan preferensi jawaban query_finance: bahasa
// profil + mata uang tampilan dikonversi dengan kurs saat ini. Kurs
// gagal diambil -> tetap Rp (dengan pemisah bahasa profil), angka
// tidak pernah tampil dalam mata uang yang salah.
func (s *transactionService) displayPrefsFor(userID uint) displayPrefs {
	lang, currency := s.userPrefs(userID)
	return s.resolveDisplayPrefs(lang, currency)
}

func (s *transactionService) resolveDisplayPrefs(lang, currency string) displayPrefs {
	if currency == "IDR" {
		return confirmationPrefs(lang)
	}
	svc := s.currencySvc
	if svc == nil {
		svc = NewCurrencyService()
	}
	rate, err := svc.Rate(context.Background(), currency)
	if err != nil {
		log.Printf("[WARN] kurs IDR->%s untuk chat gagal, jawaban tetap Rp: %v", currency, err)
		return confirmationPrefs(lang)
	}
	return displayPrefs{lang: lang, mf: moneyFormatter{currency: currency, rate: rate.Rate, lang: lang}}
}

// Teks /help dua bahasa. helpTextID adalah teks lama persis; versi en
// terjemahannya. Keduanya dipakai jawaban deterministik di
// ProcessChatMessage dan contoh prompt Gemini.
const helpTextID = "Ini yang bisa saya lakukan:\n" +
	"- Catat pengeluaran: contoh 'Beli mie ayam 15rb dari GoPay'\n" +
	"- Catat pemasukan: contoh 'Gaji masuk 5jt ke BCA'\n" +
	"- Tanya data keuangan: contoh 'Saldo GoPay berapa?', 'Pengeluaran bulan ini berapa?', '5 transaksi terakhir apa saja?'\n" +
	"- Rincian pengeluaran: contoh 'Hari ini keluar berapa? Apa aja itu, tanpa transfer ya'\n" +
	"- Terbesar & terkecil: contoh 'Pengeluaran terbesar dan terkecil hari ini buat apa?'\n" +
	"- Jumlahkan saldo rekening: contoh 'Total saldo BCA + GoPay berapa?', 'Selisih saldo BCA dan GoPay berapa?'\n" +
	"- Bandingkan: contoh 'Pemasukan vs pengeluaran bulan ini gimana?', 'Pengeluaran bulan ini vs bulan lalu?'\n" +
	"- Pertanyaan lanjutan juga bisa: setelah bertanya, cukup tulis 'apa aja itu?', 'yang terbesar?', atau 'kalau tanpa transfer?'\n" +
	"- Atur saldo wallet: contoh 'Update saldo GoPay 100rb'\n" +
	"- Buat wallet baru: contoh 'Buat wallet Dana 50rb'\n" +
	"- Transfer antar wallet: contoh 'Transfer 100rb dari BCA ke GoPay'\n" +
	"- Lihat riwayat lengkap di halaman History, atau tanya 'transaksi terakhir' di sini\n" +
	"- Ralat transaksi: contoh 'Ralat, beli matrai tadi 12k harganya'\n" +
	"- Batalkan transaksi terakhir: contoh 'Batalkan transaksi terakhir'\n" +
	"Cukup tulis dengan bahasa sehari-hari."

const helpTextEN = "Here's what I can do:\n" +
	"- Record an expense: e.g. 'Beli mie ayam 15rb dari GoPay' or 'Bought noodles 15k from GoPay'\n" +
	"- Record income: e.g. 'Gaji masuk 5jt ke BCA' or 'Salary 5jt into BCA'\n" +
	"- Ask about your finances: e.g. 'Saldo GoPay berapa?', 'How much did I spend this month?', 'What are my last 5 transactions?'\n" +
	"- Expense breakdown: e.g. 'Hari ini keluar berapa? Apa aja itu, tanpa transfer ya'\n" +
	"- Largest & smallest: e.g. 'What were my largest and smallest expenses today?'\n" +
	"- Add up account balances: e.g. 'Total saldo BCA + GoPay berapa?', 'What's the difference between my BCA and GoPay balances?'\n" +
	"- Compare: e.g. 'Pemasukan vs pengeluaran bulan ini gimana?', 'This month's spending vs last month?'\n" +
	"- Follow-ups work too: after asking, just write 'apa aja itu?', 'yang terbesar?', or 'kalau tanpa transfer?'\n" +
	"- Set a wallet balance: e.g. 'Update saldo GoPay 100rb'\n" +
	"- Create a new wallet: e.g. 'Buat wallet Dana 50rb'\n" +
	"- Transfer between wallets: e.g. 'Transfer 100rb dari BCA ke GoPay'\n" +
	"- See the full history on the History page, or ask for 'transaksi terakhir' here\n" +
	"- Correct a transaction: e.g. 'Ralat, beli matrai tadi 12k harganya'\n" +
	"- Cancel the last transaction: e.g. 'Batalkan transaksi terakhir'\n" +
	"Just write in everyday language, Indonesian or English."

func helpText(lang string) string {
	if lang == "en" {
		return helpTextEN
	}
	return helpTextID
}

// isHelpRequest: permintaan bantuan persis (tanpa kata lain) dijawab
// deterministik dari helpText sesuai bahasa profil, tidak bergantung
// Gemini menuruti instruksi bahasa.
func isHelpRequest(message string) bool {
	switch strings.ToLower(strings.TrimSpace(message)) {
	case "/help", "help", "bantuan", "cara pakai", "panduan":
		return true
	}
	return false
}

// cancelErrorMessage menerjemahkan sentinel error pembatalan untuk
// jawaban chat; detail tambahan berbahasa Indonesia pada error
// terbungkus hanya ditampilkan untuk profil id.
func cancelErrorMessage(err error, p displayPrefs) string {
	if p.lang != "en" {
		return err.Error()
	}
	switch {
	case errors.Is(err, ErrTransactionNotFound):
		return "Transaction not found."
	case errors.Is(err, ErrCancelInsufficientBalance):
		return "This transaction can't be cancelled because the wallet balance isn't enough to reverse this income."
	case errors.Is(err, ErrTransferPairNotFound):
		return "This transfer/top-up can't be cancelled because its counterpart transaction wasn't found."
	case errors.Is(err, ErrNoTransactionToCancel):
		return "There's no transaction to cancel."
	}
	return err.Error()
}
