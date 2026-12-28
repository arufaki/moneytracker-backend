package controllers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"money-tracker-ai/models"
	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type stubTransactionService struct {
	listLimit   int
	listOffset  int
	listDate    string
	cancelErr   error
	cancelledID uint
}

func (s *stubTransactionService) ProcessChatMessage(userID uint, userMessage string, history []models.ChatHistoryItem) (*models.ChatResponse, error) {
	return nil, nil
}

func (s *stubTransactionService) ListTransactions(userID uint, limit, offset int, date string) (*models.TransactionListResponse, error) {
	s.listLimit = limit
	s.listOffset = offset
	s.listDate = date
	return &models.TransactionListResponse{
		Data:   []models.TransactionListItem{},
		Total:  0,
		Limit:  limit,
		Offset: offset,
	}, nil
}

func (s *stubTransactionService) CancelTransaction(userID, transactionID uint) (*models.CancelTransactionResult, error) {
	s.cancelledID = transactionID
	if s.cancelErr != nil {
		return nil, s.cancelErr
	}
	return &models.CancelTransactionResult{
		CancelledIDs: []uint{transactionID},
		Wallets:      []models.Wallet{{ID: 1, UserID: userID, Name: "GoPay", Balance: 100000}},
	}, nil
}

func transactionTestRouter(stub *stubTransactionService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("userID", uint(1))
		c.Next()
	})
	ctrl := NewTransactionController(stub)
	r.GET("/api/transactions", ctrl.ListTransactions)
	r.DELETE("/api/transactions/:id", ctrl.DeleteTransaction)
	return r
}

func TestListTransactionsParams(t *testing.T) {
	cases := []struct {
		url        string
		wantStatus int
		wantLimit  int
		wantOffset int
	}{
		{"/api/transactions", http.StatusOK, 20, 0},
		{"/api/transactions?limit=5&offset=10", http.StatusOK, 5, 10},
		{"/api/transactions?limit=500", http.StatusOK, 100, 0},
		{"/api/transactions?limit=0", http.StatusBadRequest, 0, 0},
		{"/api/transactions?limit=-1", http.StatusBadRequest, 0, 0},
		{"/api/transactions?limit=abc", http.StatusBadRequest, 0, 0},
		{"/api/transactions?offset=-1", http.StatusBadRequest, 0, 0},
		{"/api/transactions?offset=xyz", http.StatusBadRequest, 0, 0},
		{"/api/transactions?date=2026-12-28", http.StatusOK, 20, 0},
		{"/api/transactions?date=28-12-2026", http.StatusBadRequest, 0, 0},
		{"/api/transactions?date=2026-13-01", http.StatusBadRequest, 0, 0},
	}
	for _, tc := range cases {
		stub := &stubTransactionService{}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		transactionTestRouter(stub).ServeHTTP(w, req)
		if w.Code != tc.wantStatus {
			t.Errorf("GET %s status = %d, want %d (body %s)", tc.url, w.Code, tc.wantStatus, w.Body.String())
			continue
		}
		if tc.wantStatus == http.StatusOK && (stub.listLimit != tc.wantLimit || stub.listOffset != tc.wantOffset) {
			t.Errorf("GET %s limit/offset = %d/%d, want %d/%d", tc.url, stub.listLimit, stub.listOffset, tc.wantLimit, tc.wantOffset)
		}
	}
}

func TestDeleteTransactionResponses(t *testing.T) {
	cases := []struct {
		id         string
		cancelErr  error
		wantStatus int
	}{
		{"7", nil, http.StatusOK},
		{"abc", nil, http.StatusBadRequest},
		{"0", nil, http.StatusBadRequest},
		{"-1", nil, http.StatusBadRequest},
		{"7", services.ErrTransactionNotFound, http.StatusNotFound},
		{"7", fmt.Errorf("%w Saldo GoPay sekarang Rp 0.", services.ErrCancelInsufficientBalance), http.StatusConflict},
		{"7", services.ErrTransferPairNotFound, http.StatusConflict},
	}
	for _, tc := range cases {
		stub := &stubTransactionService{cancelErr: tc.cancelErr}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodDelete, "/api/transactions/"+tc.id, nil)
		transactionTestRouter(stub).ServeHTTP(w, req)
		if w.Code != tc.wantStatus {
			t.Errorf("DELETE id=%s err=%v status = %d, want %d (body %s)", tc.id, tc.cancelErr, w.Code, tc.wantStatus, w.Body.String())
			continue
		}
		var body map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Errorf("DELETE id=%s invalid JSON: %v", tc.id, err)
			continue
		}
		if tc.wantStatus == http.StatusOK {
			data, ok := body["data"].(map[string]interface{})
			if !ok || body["success"] != true {
				t.Errorf("DELETE success body = %s", w.Body.String())
			} else if _, ok := data["cancelled_ids"]; !ok {
				t.Errorf("DELETE success body missing cancelled_ids: %s", w.Body.String())
			}
		} else if body["success"] != false || body["error"] == nil || body["error"] == "" {
			t.Errorf("DELETE error body = %s, want success=false with error message", w.Body.String())
		}
	}
}
