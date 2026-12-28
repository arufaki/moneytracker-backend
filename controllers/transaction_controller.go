package controllers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type TransactionController struct {
	service services.TransactionService
}

func NewTransactionController(service services.TransactionService) *TransactionController {
	return &TransactionController{service: service}
}

// ListTransactions handles GET /api/transactions?limit=&offset=&date=.
// Default limit is 20, maximum 100 (larger values are capped); offset
// defaults to 0. Non-numeric or negative values are rejected with 400.
// An optional date ("YYYY-MM-DD") returns only that Asia/Jakarta day's
// real expenses (no transfers/top-ups), for the daily chart detail.
func (ctrl *TransactionController) ListTransactions(c *gin.Context) {
	userID := c.MustGet("userID").(uint)

	limit := 20
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Parameter limit harus berupa angka positif."})
			return
		}
		limit = parsed
		if limit > 100 {
			limit = 100
		}
	}

	offset := 0
	if raw := c.Query("offset"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 || parsed > 100000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Parameter offset harus berupa angka nol atau positif."})
			return
		}
		offset = parsed
	}

	date := c.Query("date")
	if date != "" {
		if _, err := time.Parse("2006-01-02", date); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Parameter date harus berformat YYYY-MM-DD."})
			return
		}
	}

	result, err := ctrl.service.ListTransactions(userID, limit, offset, date)
	if err != nil {
		log.Printf("[ERROR] ListTransactions: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	c.JSON(http.StatusOK, result)
}

// DeleteTransaction handles DELETE /api/transactions/:id, cancelling the
// transaction and reversing its effect on the wallet balance(s).
func (ctrl *TransactionController) DeleteTransaction(c *gin.Context) {
	userID := c.MustGet("userID").(uint)

	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "ID transaksi tidak valid.",
		})
		return
	}

	result, err := ctrl.service.CancelTransaction(userID, uint(id))
	if err != nil {
		switch {
		case errors.Is(err, services.ErrTransactionNotFound):
			c.JSON(http.StatusNotFound, gin.H{"success": false, "error": err.Error()})
		case errors.Is(err, services.ErrCancelInsufficientBalance),
			errors.Is(err, services.ErrTransferPairNotFound):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": err.Error()})
		default:
			log.Printf("[ERROR] CancelTransaction: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "internal server error"})
		}
		return
	}

	message := "Transaksi berhasil dibatalkan."
	if len(result.CancelledIDs) > 1 {
		message = "Transaksi transfer berhasil dibatalkan."
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": message,
		"data": gin.H{
			"cancelled_ids": result.CancelledIDs,
			"wallets":       result.Wallets,
		},
	})
}
