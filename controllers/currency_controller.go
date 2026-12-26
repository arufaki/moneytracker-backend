package controllers

import (
	"errors"
	"log"
	"net/http"

	"money-tracker-ai/services"

	"github.com/gin-gonic/gin"
)

type CurrencyController struct {
	service services.CurrencyService
}

func NewCurrencyController(service services.CurrencyService) *CurrencyController {
	return &CurrencyController{service: service}
}

// GetRate: GET /api/currency/rate?to=USD -> kurs IDR->USD untuk mata
// uang tampilan. to wajib salah satu whitelist (services); nilai lain
// 400 dan tidak pernah mencapai upstream.
func (ctrl *CurrencyController) GetRate(c *gin.Context) {
	rate, err := ctrl.service.Rate(c.Request.Context(), c.Query("to"))
	if err != nil {
		if errors.Is(err, services.ErrInvalidCurrency) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		// Detail upstream hanya ke log; klien menerima error generik.
		log.Printf("[ERROR] GetRate: %v", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": services.ErrCurrencyRateUnavailable.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": rate})
}
