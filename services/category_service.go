package services

import (
	"errors"
	"money-tracker-ai/models"
	"money-tracker-ai/repositories"
)

type CategoryService interface {
	GetAllCategories(userID uint) ([]models.Category, error)
	GetCategoryByID(id uint, userID uint) (*models.Category, error)
	CreateCategory(userID uint, name string, categoryType string) (*models.Category, error)
	DeleteCategory(id uint, userID uint) error
}

// User-facing category errors; controllers map anything else to a
// generic 500 so DB errors do not leak.
var (
	ErrCategoryNameEmpty    = errors.New("category name cannot be empty")
	ErrCategoryTypeInvalid  = errors.New("type must be 'income' or 'expense'")
	ErrCategoryAlreadyExist = errors.New("category already exists")
	ErrCategoryNotFound     = errors.New("category not found")
	ErrCategoryGlobal       = errors.New("cannot delete global default category")
)

type categoryService struct {
	repo repositories.CategoryRepository
}

func NewCategoryService(repo repositories.CategoryRepository) CategoryService {
	return &categoryService{repo: repo}
}

func (s *categoryService) GetAllCategories(userID uint) ([]models.Category, error) {
	return s.repo.FindAll(userID)
}

func (s *categoryService) GetCategoryByID(id uint, userID uint) (*models.Category, error) {
	return s.repo.FindByID(id, userID)
}

func (s *categoryService) CreateCategory(userID uint, name string, categoryType string) (*models.Category, error) {
	name = sanitizeDisplayName(name)
	if name == "" {
		return nil, ErrCategoryNameEmpty
	}
	if categoryType != "income" && categoryType != "expense" {
		return nil, ErrCategoryTypeInvalid
	}

	existing, _ := s.repo.FindByName(name, userID)
	if existing != nil {
		return nil, ErrCategoryAlreadyExist
	}

	uid := userID
	category := &models.Category{
		UserID: &uid,
		Name:   name,
		Type:   categoryType,
	}
	err := s.repo.Create(category)
	if err != nil {
		return nil, err
	}
	return category, nil
}

func (s *categoryService) DeleteCategory(id uint, userID uint) error {
	cat, err := s.repo.FindByID(id, userID)
	if err != nil {
		return ErrCategoryNotFound
	}
	if cat.UserID == nil {
		return ErrCategoryGlobal
	}
	return s.repo.Delete(id, userID)
}
