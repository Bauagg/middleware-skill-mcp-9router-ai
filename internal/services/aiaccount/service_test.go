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
