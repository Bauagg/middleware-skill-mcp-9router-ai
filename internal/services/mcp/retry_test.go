package mcp

import (
	"testing"
	"time"
)

// Server yang mati saat chat pertama (misalnya sedang di-deploy) ditunggu lagi di chat berikutnya.
func TestNeedsFirstList(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		conn *conn
		want bool
	}{
		"belum pernah dicoba":   {&conn{}, true},
		"baru saja gagal":       {&conn{failedAt: now.Add(-time.Second)}, false},
		"gagal lalu lewat jeda": {&conn{failedAt: now.Add(-time.Minute)}, true},
		"daftar sudah ada":      {&conn{refreshedAt: &now, failedAt: now.Add(-time.Minute)}, false},
	} {
		if got := tc.conn.needsFirstList(now); got != tc.want {
			t.Errorf("%s: dapat %v, seharusnya %v", name, got, tc.want)
		}
	}
}
