package apikey

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// Repository adalah akses ke tabel m_api_keys.
type Repository struct {
	db *gorm.DB
}

// NewRepository membuat repository di atas koneksi GORM.
func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

// List mengambil key milik user, terbaru dulu.
func (r *Repository) List(ctx context.Context, userID string) ([]APIKey, error) {
	var rows []APIKey
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at DESC").Find(&rows).Error
	return rows, err
}

// Count menghitung key milik user.
func (r *Repository) Count(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&APIKey{}).Where("user_id = ?", userID).Count(&n).Error
	return n, err
}

// Create menyimpan key baru.
func (r *Repository) Create(ctx context.Context, row *APIKey) error {
	return r.db.WithContext(ctx).Create(row).Error
}

// Delete menghapus key milik user; false bila tidak ada.
func (r *Repository) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, id).Delete(&APIKey{})
	return res.RowsAffected > 0, res.Error
}

// ByHash mengambil key dari hash-nya (gorm.ErrRecordNotFound bila tidak ada).
func (r *Repository) ByHash(ctx context.Context, hash string) (*APIKey, error) {
	var row APIKey
	if err := r.db.WithContext(ctx).First(&row, "hash = ?", hash).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// Touch mencatat waktu terakhir key dipakai.
func (r *Repository) Touch(ctx context.Context, id string, at time.Time) error {
	return r.db.WithContext(ctx).Model(&APIKey{}).Where("id = ?", id).Update("last_used_at", at).Error
}
