package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type fakeCurrencyService struct {
	rate *services.CurrencyRate
	err  error
}

func (f *fakeCurrencyService) Rate(_ context.Context, _ string) (*services.CurrencyRate, error) {
	return f.rate, f.err
}

func currencyRouter(svc services.CurrencyService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	ctrl := NewCurrencyController(svc)
	auth := func(c *gin.Context) { c.Set("userID", uint(1)); c.Next() }
	r.GET("/api/currency/rate", auth, ctrl.GetRate)
	return r
}

func TestGetCurrencyRateShape(t *testing.T) {
	r := currencyRouter(&fakeCurrencyService{rate: &services.CurrencyRate{
		From: "IDR", To: "USD", Rate: 0.000054266, Date: "2026-12-26", Source: "Frankfurter",
	}})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/currency/rate?to=USD", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	var body struct {
		Data services.CurrencyRate `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.From != "IDR" || body.Data.To != "USD" || body.Data.Rate != 0.000054266 ||
		body.Data.Date != "2026-12-26" || body.Data.Source != "Frankfurter" {
		t.Errorf("data=%+v", body.Data)
	}
}

// Whitelist endpoint memakai service asli: nilai di luar whitelist
// ditolak 400 sebelum upstream disentuh, to=IDR rate 1 tanpa fetch.
func TestGetCurrencyRateWhitelistAndIDR(t *testing.T) {
	r := currencyRouter(services.NewCurrencyService())
	for _, path := range []string{
		"/api/currency/rate?to=XXX",
		"/api/currency/rate?to=",
		"/api/currency/rate",
		"/api/currency/rate?to=USD%2F..%2Fadmin",
		"/api/currency/rate?to=https%3A%2F%2Fevil.example.com",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d body %s", path, w.Code, w.Body)
		}
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/currency/rate?to=IDR", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("IDR: status %d body %s", w.Code, w.Body)
	}
	var body struct {
		Data services.CurrencyRate `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Rate != 1 || body.Data.From != "IDR" || body.Data.To != "IDR" {
		t.Errorf("IDR data=%+v", body.Data)
	}
}

func TestGetCurrencyRateUpstreamErrorGeneric(t *testing.T) {
	r := currencyRouter(&fakeCurrencyService{err: errors.New("dial tcp secret-internal-host: i/o timeout")})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/currency/rate?to=USD", nil))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	if got := w.Body.String(); got == "" || strings.Contains(got, "secret-internal-host") {
		t.Errorf("detail upstream bocor ke klien: %s", got)
	}
}
