package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"money-tracker-ai/models"
)

// Mata uang tampilan per user. Data keuangan SELALU IDR; currency hanya
// menentukan konversi saat angka ditampilkan (frontend + jawaban chat).
// Whitelist ketat: satu-satunya nilai yang boleh masuk URL Frankfurter
// dan kolom users.currency, jadi tidak ada celah SSRF / nilai bebas.
var supportedCurrencies = map[string]bool{
	"IDR": true, "USD": true, "SGD": true, "MYR": true, "EUR": true,
	"JPY": true, "GBP": true, "AUD": true, "CNY": true, "THB": true,
}

var (
	ErrInvalidCurrency         = errors.New("mata uang tidak didukung")
	ErrCurrencyRateUnavailable = errors.New("kurs mata uang sedang tidak tersedia")
)

// NormalizeCurrency: trim + uppercase, lalu cek whitelist. Mengembalikan
// kode kanonis ("USD") atau ok=false untuk nilai lain apa pun.
func NormalizeCurrency(raw string) (string, bool) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if !supportedCurrencies[code] {
		return "", false
	}
	return code, true
}

// CurrencyRate adalah kurs IDR -> To (1 IDR = Rate unit To).
type CurrencyRate struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Rate   float64 `json:"rate"`
	Date   string  `json:"date"`
	Source string  `json:"source"`
}

type CurrencyService interface {
	// Rate mengembalikan kurs IDR->to. to di luar whitelist ->
	// ErrInvalidCurrency; upstream gagal dan tidak ada cache ->
	// ErrCurrencyRateUnavailable.
	Rate(ctx context.Context, to string) (*CurrencyRate, error)
}

// frankfurterBaseURL: endpoint v2 tanpa kredensial, terverifikasi
// GET /v2/rate/IDR/USD -> {"date":"2026-12-26","base":"IDR",
// "quote":"USD","rate":0.000054266}. Path hanya dibangun dari kode
// whitelist di atas, tidak pernah dari input mentah klien.
const frankfurterBaseURL = "https://api.frankfurter.dev/v2/rate/IDR/"

const currencyCacheTTL = 12 * time.Hour

type cachedRate struct {
	rate      CurrencyRate
	fetchedAt time.Time
}

type currencyService struct {
	client *http.Client
	// fetch dan now bisa diganti di test; produksi memakai Frankfurter
	// dan jam sistem.
	fetch func(ctx context.Context, to string) (*CurrencyRate, error)
	now   func() time.Time

	mu    sync.Mutex
	cache map[string]cachedRate
}

// sharedCurrencyService: satu cache per proses dipakai endpoint kurs
// dan jawaban chat, supaya keduanya memakai rate yang sama dan
// upstream tidak dipanggil berulang.
var sharedCurrencyService = newCurrencyService(nil)

func NewCurrencyService() CurrencyService { return sharedCurrencyService }

func newCurrencyService(fetch func(ctx context.Context, to string) (*CurrencyRate, error)) *currencyService {
	s := &currencyService{
		client: &http.Client{Timeout: 5 * time.Second},
		now:    time.Now,
		cache:  make(map[string]cachedRate),
	}
	if fetch != nil {
		s.fetch = fetch
	} else {
		s.fetch = s.fetchFrankfurterRate
	}
	return s
}

func (s *currencyService) Rate(ctx context.Context, to string) (*CurrencyRate, error) {
	code, ok := NormalizeCurrency(to)
	if !ok {
		return nil, ErrInvalidCurrency
	}
	if code == "IDR" {
		return &CurrencyRate{
			From: "IDR", To: "IDR", Rate: 1,
			Date: s.now().In(jakartaLocation).Format("2006-01-02"), Source: "Frankfurter",
		}, nil
	}

	s.mu.Lock()
	cached, hasCached := s.cache[code]
	s.mu.Unlock()
	if hasCached && s.now().Sub(cached.fetchedAt) < currencyCacheTTL {
		rate := cached.rate
		return &rate, nil
	}

	fresh, err := s.fetch(ctx, code)
	if err != nil {
		// Stale fallback: kurs lama lebih baik daripada error, selama
		// pernah berhasil diambil. Tanpa cache sama sekali -> error
		// generik, jangan pernah mengarang angka.
		if hasCached {
			log.Printf("[WARN] kurs IDR->%s gagal diperbarui, memakai cache lama: %v", code, err)
			rate := cached.rate
			return &rate, nil
		}
		log.Printf("[WARN] kurs IDR->%s tidak tersedia: %v", code, err)
		return nil, ErrCurrencyRateUnavailable
	}

	s.mu.Lock()
	s.cache[code] = cachedRate{rate: *fresh, fetchedAt: s.now()}
	s.mu.Unlock()
	return fresh, nil
}

func (s *currencyService) fetchFrankfurterRate(ctx context.Context, to string) (*CurrencyRate, error) {
	// to sudah pasti whitelist (dicek di Rate), jadi URL aman dibangun.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, frankfurterBaseURL+to, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("frankfurter status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	return parseFrankfurterRate(body, to)
}

// parseFrankfurterRate memvalidasi respons upstream sebelum dipercaya:
// base/quote harus cocok dengan yang diminta, tanggal valid, dan rate
// masuk akal. Semua target non-IDR dari IDR bernilai < 1 (terbesar JPY
// ~0,0085); rate >= 1 atau <= 0 berarti respons rusak/terbalik.
func parseFrankfurterRate(body []byte, to string) (*CurrencyRate, error) {
	var raw struct {
		Date  string  `json:"date"`
		Base  string  `json:"base"`
		Quote string  `json:"quote"`
		Rate  float64 `json:"rate"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("frankfurter response: %w", err)
	}
	if raw.Base != "IDR" || raw.Quote != to {
		return nil, fmt.Errorf("frankfurter base/quote %s/%s, mau IDR/%s", raw.Base, raw.Quote, to)
	}
	if _, err := time.Parse("2006-01-02", raw.Date); err != nil {
		return nil, fmt.Errorf("frankfurter date %q tidak valid", raw.Date)
	}
	if math.IsNaN(raw.Rate) || math.IsInf(raw.Rate, 0) || raw.Rate <= 0 || raw.Rate >= 1 {
		return nil, fmt.Errorf("frankfurter rate %v tidak masuk akal untuk IDR->%s", raw.Rate, to)
	}
	return &CurrencyRate{From: "IDR", To: to, Rate: raw.Rate, Date: raw.Date, Source: "Frankfurter"}, nil
}

// moneyFormatter memformat nominal IDR ke mata uang tampilan:
// dikonversi dengan rate lalu diformat mengikuti bahasa profil
// (id: pemisah ribuan titik, desimal koma; en: sebaliknya). IDR/JPY
// 0 desimal, mata uang lain 2 desimal. Prefix kode mata uang
// ("USD 54,27" / "USD 54.27") supaya tidak ambigu antar simbol $/¥;
// IDR tetap "Rp 1.000.000" / "Rp 1,000,000".
type moneyFormatter struct {
	currency string
	rate     float64
	lang     string // "id" (default) atau "en"
}

var idrFormatter = moneyFormatter{currency: "IDR", rate: 1, lang: "id"}

func (mf moneyFormatter) decimals() int {
	if mf.currency == "IDR" || mf.currency == "JPY" {
		return 0
	}
	return 2
}

func (mf moneyFormatter) format(amountIDR float64) string {
	decimals := mf.decimals()
	scale := math.Pow10(decimals)
	scaled := int64(math.Round(amountIDR * mf.rate * scale))
	sign := ""
	if scaled < 0 {
		sign = "-"
		scaled = -scaled
	}

	groupSep, decimalSep := byte('.'), ","
	if mf.lang == "en" {
		groupSep, decimalSep = ',', "."
	}
	whole := fmt.Sprintf("%d", scaled/int64(scale))
	var grouped strings.Builder
	for i, digit := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			grouped.WriteByte(groupSep)
		}
		grouped.WriteRune(digit)
	}

	prefix := mf.currency
	if mf.currency == "IDR" {
		prefix = "Rp"
	}
	if decimals == 0 {
		return sign + prefix + " " + grouped.String()
	}
	return fmt.Sprintf("%s%s %s%s%0*d", sign, prefix, grouped.String(), decimalSep, decimals, scaled%int64(scale))
}

// signed memformat nominal transaksi dengan tanda arah, mis.
// -USD 1,63 untuk pengeluaran dan +Rp 5.000.000 untuk pemasukan.
func (mf moneyFormatter) signed(amountIDR float64, txType string) string {
	if txType == string(models.TransactionTypeExpense) {
		return "-" + mf.format(math.Abs(amountIDR))
	}
	return "+" + mf.format(math.Abs(amountIDR))
}
