package aiaccount

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAttempt(t *testing.T) {
	hang := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	if err := attempt(context.Background(), time.Millisecond, hang); !errors.Is(err, ErrSlow) {
		t.Errorf("akun yang macet seharusnya ErrSlow, dapat %v", err)
	}
	if err := attempt(context.Background(), time.Minute, func(context.Context) error { return ErrAuth }); !errors.Is(err, ErrAuth) || errors.Is(err, ErrSlow) {
		t.Errorf("kesalahan akun berubah menjadi %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if err := attempt(ctx, time.Minute, hang); errors.Is(err, ErrSlow) {
		t.Errorf("waktu seluruh permintaan habis bukan ErrSlow: %v", err)
	}
	if err := attempt(context.Background(), time.Minute, func(context.Context) error { return nil }); err != nil {
		t.Errorf("berhasil malah %v", err)
	}
}

func TestSlowLast(t *testing.T) {
	s := &Service{}
	order := func() string {
		cands := []candidate{{acc: &Account{ID: "a"}}, {acc: &Account{ID: "b"}}, {acc: &Account{ID: "c"}}}
		s.slowLast(cands)
		return cands[0].acc.ID + cands[1].acc.ID + cands[2].acc.ID
	}
	if got := order(); got != "abc" {
		t.Errorf("urutan awal %s", got)
	}
	s.markSlow("a")
	if got := order(); got != "bca" {
		t.Errorf("akun macet seharusnya terakhir, dapat %s", got)
	}
	s.markSlow("b")
	s.markSlow("c")
	if got := order(); got != "abc" {
		t.Errorf("semua macet: urutan prioritas, dapat %s", got)
	}
	s.slow.Store("a", time.Now().Add(-time.Second))
	if got := order(); got != "abc" {
		t.Errorf("sesudah masa macet lewat, dapat %s", got)
	}
}

func TestOtherProvidersFirst(t *testing.T) {
	gemini, claude := &Provider{ID: "gemini"}, &Provider{ID: "claude"}
	rest := []candidate{{acc: &Account{ID: "g2"}, p: gemini}, {acc: &Account{ID: "g3"}, p: gemini}, {acc: &Account{ID: "c1"}, p: claude}}
	otherProvidersFirst(rest, "gemini")
	if got := rest[0].acc.ID + rest[1].acc.ID + rest[2].acc.ID; got != "c1g2g3" {
		t.Errorf("urutan %s, seharusnya provider lain dulu", got)
	}
}
