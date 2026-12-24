package mcp

import (
	"context"
	"testing"
	"time"
)

// Chat kedua menunggu daftar tool yang sedang diambil chat pertama.
func TestRefreshWaitsForRunningOne(t *testing.T) {
	running := make(chan struct{})
	c := &conn{refreshing: running}
	returned := make(chan struct{})
	go func() {
		(&Service{}).refresh(context.Background(), c, 5*time.Second)
		close(returned)
	}()

	select {
	case <-returned:
		t.Fatal("refresh kembali sebelum daftar tool didapat")
	case <-time.After(50 * time.Millisecond):
	}
	close(running)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("refresh tidak kembali setelah daftar tool didapat")
	}

	// server yang menggantung tidak menahan chat selamanya
	(&Service{}).refresh(context.Background(), &conn{refreshing: make(chan struct{})}, 10*time.Millisecond)
}
