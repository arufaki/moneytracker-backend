package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"money-tracker-ai/models"
	"money-tracker-ai/repositories"
)

func TestNormalizeCurrencyWhitelist(t *testing.T) {
	for _, code := range []string{"IDR", "USD", "SGD", "MYR", "EUR", "JPY", "GBP", "AUD", "CNY", "THB"} {
		if got, ok := NormalizeCurrency(code); !ok || got != code {
			t.Errorf("NormalizeCurrency(%q) = %q,%v", code, got, ok)
		}
	}
	if got, ok := NormalizeCurrency(" usd "); !ok || got != "USD" {
		t.Errorf("lowercase/trim = %q,%v", got, ok)
	}
	for _, bad := range []string{"", "US", "USDD", "XXX", "BTC", "USD/USD", "../USD", "USD?x=1", "US D"} {
		if _, ok := NormalizeCurrency(bad); ok {
			t.Errorf("NormalizeCurrency(%q) diterima, mau ditolak", bad)
		}
	}
}

func TestNormalizeLanguageWhitelist(t *testing.T) {
	for raw, want := range map[string]string{"id": "id", "en": "en", " EN ": "en", "Id": "id"} {
		if got, ok := NormalizeLanguage(raw); !ok || got != want {
			t.Errorf("NormalizeLanguage(%q) = %q,%v mau %q", raw, got, ok, want)
		}
	}
	for _, bad := range []string{"", "fr", "english", "id-ID", "e", "enn"} {
		if _, ok := NormalizeLanguage(bad); ok {
			t.Errorf("NormalizeLanguage(%q) diterima, mau ditolak", bad)
		}
	}
}

func TestParseFrankfurterRate(t *testing.T) {
	rate, err := parseFrankfurterRate(
		[]byte(`{"date":"2026-12-26","base":"IDR","quote":"USD","rate":0.000054266}`), "USD")
	if err != nil {
		t.Fatal(err)
	}
	if rate.From != "IDR" || rate.To != "USD" || rate.Rate != 0.000054266 ||
		rate.Date != "2026-12-26" || rate.Source != "Frankfurter" {
		t.Errorf("rate=%+v", rate)
	}

	for name, body := range map[string]string{
		"base mismatch":  `{"date":"2026-12-26","base":"USD","quote":"USD","rate":0.00005}`,
		"quote mismatch": `{"date":"2026-12-26","base":"IDR","quote":"EUR","rate":0.00005}`,
		"rate nol":       `{"date":"2026-12-26","base":"IDR","quote":"USD","rate":0}`,
		"rate negatif":   `{"date":"2026-12-26","base":"IDR","quote":"USD","rate":-0.1}`,
		"rate terbalik":  `{"date":"2026-12-26","base":"IDR","quote":"USD","rate":18428}`,
		"rate satu":      `{"date":"2026-12-26","base":"IDR","quote":"USD","rate":1}`,
		"tanggal rusak":  `{"date":"26-12-2026","base":"IDR","quote":"USD","rate":0.00005}`,
		"bukan json":     `rate=0.00005`,
	} {
		if _, err := parseFrankfurterRate([]byte(body), "USD"); err == nil {
			t.Errorf("%s: diterima, mau ditolak", name)
		}
	}
}

func TestCurrencyRateCacheStaleAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	calls := 0
	fail := false
	svc := newCurrencyService(func(_ context.Context, to string) (*CurrencyRate, error) {
		calls++
		if fail {
			return nil, errors.New("upstream down")
		}
		return &CurrencyRate{From: "IDR", To: to, Rate: 0.000054266, Date: "2026-12-26", Source: "Frankfurter"}, nil
	})
	svc.now = func() time.Time { return now }

	// IDR tidak pernah fetch; nilai di luar whitelist ditolak sebelum fetch.
	rate, err := svc.Rate(context.Background(), "IDR")
	if err != nil || rate.Rate != 1 || calls != 0 {
		t.Fatalf("IDR: rate=%+v err=%v calls=%d", rate, err, calls)
	}
	if _, err := svc.Rate(context.Background(), "XXX"); !errors.Is(err, ErrInvalidCurrency) || calls != 0 {
		t.Fatalf("XXX: err=%v calls=%d", err, calls)
	}

	// Fetch pertama lalu cache segar dipakai ulang.
	if _, err := svc.Rate(context.Background(), "usd"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Rate(context.Background(), "USD"); err != nil || calls != 1 {
		t.Fatalf("cache segar: err=%v calls=%d, mau 1", err, calls)
	}

	// Lewat TTL + upstream gagal: stale fallback dari cache lama.
	now = now.Add(currencyCacheTTL + time.Hour)
	fail = true
	rate, err = svc.Rate(context.Background(), "USD")
	if err != nil || rate.Rate != 0.000054266 {
		t.Fatalf("stale fallback: rate=%+v err=%v", rate, err)
	}

	// Tanpa cache sama sekali + upstream gagal: error generik.
	if _, err := svc.Rate(context.Background(), "EUR"); !errors.Is(err, ErrCurrencyRateUnavailable) {
		t.Fatalf("tanpa cache: err=%v", err)
	}

	// Upstream pulih setelah TTL: fetch ulang.
	fail = false
	if _, err := svc.Rate(context.Background(), "USD"); err != nil {
		t.Fatal(err)
	}
	if calls != 4 { // USD, USD(stale attempt), EUR, USD refetch
		t.Errorf("calls=%d, mau 4", calls)
	}
}

func TestMoneyFormatterConversionAndLanguage(t *testing.T) {
	cases := []struct {
		mf     moneyFormatter
		amount float64
		want   string
	}{
		// Contoh kontrak: Rp 1.000.000 dengan rate Frankfurter contoh.
		{moneyFormatter{currency: "USD", rate: 0.000054266, lang: "id"}, 1000000, "USD 54,27"},
		{moneyFormatter{currency: "USD", rate: 0.000054266, lang: "en"}, 1000000, "USD 54.27"},
		{moneyFormatter{currency: "IDR", rate: 1, lang: "id"}, 1000000, "Rp 1.000.000"},
		{moneyFormatter{currency: "IDR", rate: 1, lang: "en"}, 1000000, "Rp 1,000,000"},
		// JPY 0 desimal.
		{moneyFormatter{currency: "JPY", rate: 0.0085, lang: "id"}, 1000000, "JPY 8.500"},
		{moneyFormatter{currency: "JPY", rate: 0.0085, lang: "en"}, 1000000, "JPY 8,500"},
		// 2 desimal selalu tampil untuk mata uang lain.
		{moneyFormatter{currency: "EUR", rate: 0.00005, lang: "id"}, 1000000, "EUR 50,00"},
		{moneyFormatter{currency: "USD", rate: 0.000054266, lang: "en"}, -1000000, "-USD 54.27"},
		{moneyFormatter{currency: "USD", rate: 0.000054266, lang: "id"}, 0, "USD 0,00"},
	}
	for _, tc := range cases {
		if got := tc.mf.format(tc.amount); got != tc.want {
			t.Errorf("format(%v) %s/%s = %q, mau %q", tc.amount, tc.mf.currency, tc.mf.lang, got, tc.want)
		}
	}
	usdEN := moneyFormatter{currency: "USD", rate: 0.000054266, lang: "en"}
	if got := usdEN.signed(30000, "expense"); got != "-USD 1.63" {
		t.Errorf("signed expense = %q", got)
	}
	if got := usdEN.signed(5000000, "income"); got != "+USD 271.33" {
		t.Errorf("signed income = %q", got)
	}
}

// Query finance mengikuti bahasa + mata uang tampilan profil, dan
// jatuh ke Rp bila kurs tidak tersedia.
func TestFinanceQueryEnglishUSD(t *testing.T) {
	db := financeTestDB(t)
	user := models.User{ID: 7, Email: "fura@example.com", Name: "Fura", Currency: "USD", Language: "en"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	seed := seedFinance(t, db)
	addTx(t, db, seed.gopay, seed.makanan, 30000, "expense", "Beli bakso", jakartaNoon(0))

	fakeRate := newCurrencyService(func(_ context.Context, to string) (*CurrencyRate, error) {
		return &CurrencyRate{From: "IDR", To: to, Rate: 0.000054266, Date: "2026-12-26", Source: "Frankfurter"}, nil
	})
	svc := &transactionService{
		walletRepo:   repositories.NewWalletRepository(db),
		categoryRepo: repositories.NewCategoryRepository(db),
		db:           db,
		currencySvc:  fakeRate,
	}

	// Total saldo 1.295.000 IDR -> USD 70.27 (1.295.000 * 0,000054266).
	msg, success, err := svc.handleFinanceQuery(7, &models.FinanceQuery{Kind: "total_balance"})
	if err != nil || !success {
		t.Fatalf("total_balance: success=%v err=%v msg=%s", success, err, msg)
	}
	if !strings.Contains(msg, "Your total balance across all wallets is USD 70.27 from 3 wallets.") {
		t.Errorf("total_balance en/USD = %q", msg)
	}

	msg, _, err = svc.handleFinanceQuery(7, &models.FinanceQuery{Kind: "monthly_expense", Period: "today"})
	if err != nil {
		t.Fatal(err)
	}
	// 30.000 IDR -> USD 1.63; label periode English.
	if !strings.Contains(msg, "Total expenses today") || !strings.Contains(msg, "USD 1.63") ||
		!strings.Contains(msg, "excluding transfers") {
		t.Errorf("monthly_expense en/USD = %q", msg)
	}

	// Kurs gagal + tanpa cache: tetap Rp, bahasa tetap English.
	svc.currencySvc = newCurrencyService(func(_ context.Context, _ string) (*CurrencyRate, error) {
		return nil, errors.New("upstream down")
	})
	msg, _, err = svc.handleFinanceQuery(7, &models.FinanceQuery{Kind: "total_balance"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "Rp 1,295,000") || strings.Contains(msg, "USD") {
		t.Errorf("fallback Rp en = %q", msg)
	}
}

func TestHelpTextAndRequest(t *testing.T) {
	if !strings.Contains(helpText("en"), "Here's what I can do:") {
		t.Error("help en salah")
	}
	if !strings.Contains(helpText("id"), "Ini yang bisa saya lakukan:") {
		t.Error("help id salah")
	}
	for _, msg := range []string{"/help", " help ", "BANTUAN", "cara pakai", "panduan"} {
		if !isHelpRequest(msg) {
			t.Errorf("isHelpRequest(%q) = false", msg)
		}
	}
	for _, msg := range []string{"help me record 50k", "beli bakso", ""} {
		if isHelpRequest(msg) {
			t.Errorf("isHelpRequest(%q) = true", msg)
		}
	}
	// Instruksi prompt membawa bahasa terpilih + teks help English.
	en := buildLanguageInstruction("en")
	if !strings.Contains(en, "English") || !strings.Contains(en, "Here") {
		t.Errorf("instruksi en = %q", en)
	}
	if !strings.Contains(buildLanguageInstruction("id"), "Bahasa Indonesia") {
		t.Error("instruksi id salah")
	}
}

// /help dijawab deterministik sesuai bahasa profil tanpa memanggil AI
// (fake AI mengembalikan intent nil: kalau dipanggil, kode akan panic).
func TestProcessChatHelpBypassesAI(t *testing.T) {
	db := financeTestDB(t)
	user := models.User{ID: 7, Email: "fura@example.com", Name: "Fura", Currency: "IDR", Language: "en"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	svc := &transactionService{aiSvc: &fakeAIService{intent: nil}, db: db}
	resp, err := svc.ProcessChatMessage(7, "/help", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Success || !strings.Contains(resp.Message, "Here's what I can do:") {
		t.Errorf("help en = %+v", resp)
	}
}

// Konfirmasi mutasi mengikuti bahasa profil, nominal tetap IDR.
func TestProcessChatConfirmationEnglish(t *testing.T) {
	db := financeTestDB(t)
	user := models.User{ID: 7, Email: "fura@example.com", Name: "Fura", Currency: "USD", Language: "en"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	intent := &models.ParsedIntent{
		Intent:  models.IntentManageWallet,
		Actions: []models.ParsedAction{{Action: models.ActionSetBalance, Wallet: "GoPay", Balance: 100000}},
	}
	wallets := &fakeWalletRepo{wallet: &models.Wallet{ID: 1, UserID: 7, Name: "GoPay", Balance: 50000}}
	svc := &transactionService{
		aiSvc: &fakeAIService{intent: intent}, walletRepo: wallets,
		categoryRepo: &fakeCategoryRepo{}, db: db,
	}
	resp, err := svc.ProcessChatMessage(7, "update saldo GoPay 100rb", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Message, "GoPay wallet balance updated to Rp 100,000.") {
		t.Errorf("konfirmasi en = %q", resp.Message)
	}
}
