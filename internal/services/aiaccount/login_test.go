package aiaccount

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Bauagg/middleware-skill-ai/internal/clients/loginbrowser"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// slowPool meniru browser per user yang lama menyala lalu gagal.
type slowPool struct {
	release  chan struct{}
	err      error
	released []string
}

func (p *slowPool) Acquire(ctx context.Context, id string) (*loginbrowser.Browser, error) {
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return nil, p.err
}
func (p *slowPool) Release(_ context.Context, id string, _ *loginbrowser.Browser) {
	p.released = append(p.released, id)
}
func (p *slowPool) Available(context.Context) bool { return true }
func (p *slowPool) Shared() bool                   { return false }

func TestLoginStartsInBackgroundAndReportsFailure(t *testing.T) {
	pool := &slowPool{release: make(chan struct{}), err: errors.New("browser login tidak siap tepat waktu")}
	s := &Service{}
	s.SetLoginPool(pool)
	ls := &loginSession{id: "abc", ticket: "tiket", ready: make(chan struct{}), userID: "u1",
		expires: time.Now().Add(loginTTL), state: LoginWaiting}
	s.logins.active = map[string]*loginSession{ls.id: ls}

	done := make(chan struct{})
	go func() {
		if err := s.prepareLogin(context.Background(), ls, "https://example.test"); err != nil {
			s.failLogin(ls, err)
		}
		close(done)
	}()

	// selama browser menyala: status tetap menunggu, layar menunggu
	ctx := userctx.With(context.Background(), "u1")
	v, err := s.LoginStatus(ctx, "abc")
	if err != nil || v.State != LoginWaiting {
		t.Fatalf("status saat menyala = %+v, %v", v, err)
	}
	vnc := make(chan bool, 1)
	go func() { _, ok := s.VNCAddr(context.Background(), "tiket"); vnc <- ok }()
	select {
	case <-vnc:
		t.Fatal("layar tidak menunggu browser siap")
	case <-time.After(100 * time.Millisecond):
	}

	close(pool.release)
	<-done
	if ok := <-vnc; ok {
		t.Fatal("layar terbuka padahal browser gagal")
	}
	v, err = s.LoginStatus(ctx, "abc")
	if err != nil || v.State != LoginFailed || v.Error == "" {
		t.Fatalf("status sesudah gagal = %+v, %v", v, err)
	}
	if len(pool.released) == 0 {
		t.Fatal("slot browser tidak dilepas")
	}
	if _, err := s.FinishLogin(ctx, "abc", FinishLoginInput{}); err == nil {
		t.Fatal("login gagal masih bisa disimpan")
	}
}

func TestCancelWhileStarting(t *testing.T) {
	pool := &slowPool{release: make(chan struct{}), err: errors.New("x")}
	s := &Service{}
	s.SetLoginPool(pool)
	ls := &loginSession{id: "def", ticket: "t2", ready: make(chan struct{}), userID: "u1",
		expires: time.Now().Add(loginTTL), state: LoginWaiting}
	s.logins.active = map[string]*loginSession{ls.id: ls}
	ctx := userctx.With(context.Background(), "u1")
	if err := s.CancelLogin(ctx, "def"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.logins.active["def"]; ok {
		t.Fatal("login tidak ditutup")
	}
	if len(pool.released) != 1 {
		t.Fatalf("release = %v", pool.released)
	}
}
