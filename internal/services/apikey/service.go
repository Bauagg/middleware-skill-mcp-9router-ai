package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/Bauagg/middleware-skill-ai/internal/logger"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/apperror"
)

const (
	// Prefix menandai secret key user, supaya middleware tahu key mana yang
	// perlu dicari di database (key aplikasi dari API_KEYS tidak berawalan ini).
	Prefix = "msk_"

	// maxPerUser membatasi jumlah key satu user.
	maxPerUser = 10

	// cacheTTL adalah lama hasil pencarian key disimpan di memori. Key yang
	// dihapus langsung dibuang dari cache, jadi langsung berhenti bekerja.
	cacheTTL = time.Minute
)

// Service berisi logika secret key user.
type Service struct {
	repo *Repository

	mu    sync.Mutex
	cache map[string]cached // hash -> pemilik
}

type cached struct {
	id, userID string
	exp        time.Time
}

// NewService membuat service secret key.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo, cache: map[string]cached{}}
}

// List mengembalikan key milik user (tanpa key-nya sendiri).
func (s *Service) List(ctx context.Context, userID string) ([]APIKey, error) {
	rows, err := s.repo.List(ctx, userID)
	if err != nil {
		return nil, apperror.NewInternalServerError("Gagal mengambil secret key")
	}
	return rows, nil
}

// Create membuat key baru untuk user. Key hanya dikembalikan sekali ini.
func (s *Service) Create(ctx context.Context, userID string, in CreateInput) (*Created, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, apperror.NewBadRequest("Nama key wajib diisi")
	}
	n, err := s.repo.Count(ctx, userID)
	if err != nil {
		return nil, apperror.NewInternalServerError("Gagal membuat secret key")
	}
	if n >= maxPerUser {
		return nil, apperror.NewBadRequest("Maksimal 10 secret key; hapus key yang tidak dipakai dulu")
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, apperror.NewInternalServerError("Gagal membuat secret key")
	}
	key := Prefix + base64.RawURLEncoding.EncodeToString(buf)
	row := APIKey{UserID: userID, Name: name, Prefix: key[:12], Hash: hashKey(key)}
	if err := s.repo.Create(ctx, &row); err != nil {
		return nil, apperror.NewInternalServerError("Gagal membuat secret key")
	}
	logger.Info("secret key dibuat", zap.String("user_id", userID), zap.String("prefix", row.Prefix))
	return &Created{APIKey: row, Key: key}, nil
}

// Delete menghapus key milik user; key langsung tidak bisa dipakai lagi.
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	ok, err := s.repo.Delete(ctx, userID, id)
	if err != nil {
		return apperror.NewInternalServerError("Gagal menghapus secret key")
	}
	if !ok {
		return apperror.NewNotFound("Secret key tidak ditemukan")
	}
	s.mu.Lock()
	for h, c := range s.cache {
		if c.id == id {
			delete(s.cache, h)
		}
	}
	s.mu.Unlock()
	return nil
}

// Resolve mengembalikan user_id pemilik key, atau "" bila key tidak dikenal.
// Dipakai middleware Auth untuk setiap request yang membawa key berawalan
// Prefix. Hasilnya disimpan sebentar; waktu terakhir dipakai dicatat setiap
// kali key dicari ulang di database (paling sering sekali per menit).
func (s *Service) Resolve(ctx context.Context, key string) (string, error) {
	if !strings.HasPrefix(key, Prefix) {
		return "", nil
	}
	h := hashKey(key)
	now := time.Now()
	s.mu.Lock()
	c, ok := s.cache[h]
	s.mu.Unlock()
	if ok && now.Before(c.exp) {
		return c.userID, nil
	}

	row, err := s.repo.ByHash(ctx, h)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if len(s.cache) > 10_000 { // batas memori: kosongkan saja, akan terisi lagi
		s.cache = map[string]cached{}
	}
	s.cache[h] = cached{id: row.ID, userID: row.UserID, exp: now.Add(cacheTTL)}
	s.mu.Unlock()

	go func(id string) {
		tctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.repo.Touch(tctx, id, now); err != nil {
			logger.Warn("catat pemakaian secret key gagal", zap.Error(err))
		}
	}(row.ID)
	return row.UserID, nil
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
