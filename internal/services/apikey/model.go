package apikey

import "time"

// APIKey adalah satu baris tabel m_api_keys: secret key yang dibuat user di
// halaman Profil untuk menyambungkan aplikasi lain (mis. Luma). Aplikasi itu
// mengirimnya di X-API-Key dan otomatis bertindak sebagai user pemiliknya.
// Key-nya sendiri tidak disimpan, hanya hash-nya; key hanya ditampilkan sekali
// saat dibuat.
type APIKey struct {
	ID     string `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID string `json:"user_id" gorm:"size:128;not null;index"`
	// Name hanya untuk membedakan key, mis. "Luma".
	Name string `json:"name" gorm:"size:60;not null"`
	// Prefix adalah awal key (mis. "msk_Ab12Cd34") supaya user bisa mengenali key-nya.
	Prefix string `json:"prefix" gorm:"size:16;not null"`
	// Hash adalah SHA-256 key (hex); key berasal dari 32 byte acak, jadi
	// hash tanpa salt sudah cukup dan bisa dicari langsung.
	Hash string `json:"-" gorm:"size:64;not null;uniqueIndex"`

	LastUsedAt *time.Time `json:"last_used_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

// TableName menetapkan nama tabel. Data master diberi awalan "m_".
func (APIKey) TableName() string { return "m_api_keys" }
