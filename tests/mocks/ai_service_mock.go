package mocks

import (
	"github.com/stretchr/testify/mock"
	"money-tracker-ai/models"
)

type MockAIService struct {
	mock.Mock
}

func (m *MockAIService) ParseIntentPrompt(userMessage string, history []models.ChatHistoryItem, userID uint, walletNames, categoryNames []string, language string) (*models.ParsedIntent, error) {
	args := m.Called(userMessage, history, userID, walletNames, categoryNames, language)
	if args.Get(0) != nil {
		return args.Get(0).(*models.ParsedIntent), args.Error(1)
	}
	return nil, args.Error(1)
}

func (m *MockAIService) Close() {
	m.Called()
}
