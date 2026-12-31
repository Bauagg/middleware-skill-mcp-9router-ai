package loginbrowser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
)

type fakeDocker struct {
	mu      sync.Mutex
	created map[string]clients.ContainerSpec // nama -> spec
	extra   []clients.ContainerInfo          // container lain di daftar (sisa restart)
	removed []string
	starts  int
}

func newFake() *fakeDocker { return &fakeDocker{created: map[string]clients.ContainerSpec{}} }

func (f *fakeDocker) Create(_ context.Context, s clients.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created[s.Name] = s
	return s.Name, nil
}
func (f *fakeDocker) Start(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	return nil
}
func (f *fakeDocker) Ping(context.Context) error { return nil }
func (f *fakeDocker) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.created[id]; ok {
		f.removed = append(f.removed, id)
		delete(f.created, id)
		return nil
	}
	for i, c := range f.extra {
		if c.ID == id || c.Name == id {
			f.removed = append(f.removed, c.Name)
			f.extra = append(f.extra[:i], f.extra[i+1:]...)
			return nil
		}
	}
	return nil
}
func (f *fakeDocker) List(_ context.Context, label string) ([]clients.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []clients.ContainerInfo
	for name, s := range f.created {
		out = append(out, clients.ContainerInfo{ID: name, Name: name, Labels: s.Labels, Created: time.Now()})
	}
	return append(out, f.extra...), nil
}

func writeMem(t *testing.T, mb int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "meminfo")
	data := "MemTotal:        1646592 kB\nMemFree:           81234 kB\nMemAvailable:   " +
		itoa(mb*1024) + " kB\n"
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func newTestPool(f *fakeDocker, max int, memPath string) *dockerPool {
	p := NewDockerPool(f, DockerOptions{Image: "img", Network: "net", Prefix: "dev-login-", AllowHost: "middleware",
		Max: max, MemoryMB: 768, MinFreeMB: 250, StartTimeout: time.Second, MaxAge: 20 * time.Minute}).(*dockerPool)
	p.memInfo = memPath
	p.ready = func(context.Context, *Browser) bool { return true }
	return p
}

func TestDockerPoolOneContainerPerLogin(t *testing.T) {
	f := newFake()
	p := newTestPool(f, 3, writeMem(t, 900))
	ctx := context.Background()

	a, err := p.Acquire(ctx, "aaa")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Acquire(ctx, "bbb")
	if err != nil {
		t.Fatal(err)
	}
	if a.name == b.name {
		t.Fatalf("dua login memakai browser yang sama: %s", a.name)
	}
	s := f.created["dev-login-aaa"]
	if s.Image != "img" || s.Network != "net" || !s.NoRestart || s.Labels[LabelKey] != "dev-login-" {
		t.Fatalf("spec container salah: %+v", s)
	}
	if len(s.Env) != 1 || s.Env[0] != "ALLOW_HOST=middleware" {
		t.Fatalf("ALLOW_HOST tidak diisi: %v", s.Env)
	}

	p.Release(ctx, "aaa", a)
	if _, ok := f.created["dev-login-aaa"]; ok {
		t.Fatal("container login aaa tidak dihapus sesudah selesai")
	}
	if len(p.running) != 1 {
		t.Fatalf("slot berjalan = %d, mau 1", len(p.running))
	}
}

func TestDockerPoolMaxAndMemory(t *testing.T) {
	ctx := context.Background()

	f := newFake()
	p := newTestPool(f, 2, writeMem(t, 900))
	for _, id := range []string{"a", "b"} {
		if _, err := p.Acquire(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	_, err := p.Acquire(ctx, "c")
	var full *FullError
	if !errors.As(err, &full) || full.Used != 2 || full.Max != 2 {
		t.Fatalf("mau FullError 2 dari 2, dapat %v", err)
	}
	if _, ok := f.created["dev-login-c"]; ok {
		t.Fatal("container dibuat padahal penuh")
	}

	f2 := newFake()
	p2 := newTestPool(f2, 3, writeMem(t, 200))
	if _, err := p2.Acquire(ctx, "x"); !errors.Is(err, ErrLowMemory) {
		t.Fatalf("mau ErrLowMemory, dapat %v", err)
	}
	if len(p2.running) != 0 || len(f2.created) != 0 {
		t.Fatal("slot atau container tertinggal setelah ditolak karena memori")
	}
}

func TestDockerPoolStartFailureFreesSlot(t *testing.T) {
	f := newFake()
	p := newTestPool(f, 1, writeMem(t, 900))
	p.ready = func(context.Context, *Browser) bool { return false }
	if _, err := p.Acquire(context.Background(), "slow"); err == nil {
		t.Fatal("mau error karena browser tidak siap")
	}
	if len(p.running) != 0 || len(f.created) != 0 {
		t.Fatalf("slot/container tertinggal: running=%d created=%d", len(p.running), len(f.created))
	}
}

func TestDockerPoolReap(t *testing.T) {
	f := newFake()
	p := newTestPool(f, 3, writeMem(t, 900))
	ctx := context.Background()
	if _, err := p.Acquire(ctx, "live"); err != nil {
		t.Fatal(err)
	}
	f.extra = []clients.ContainerInfo{
		{ID: "o1", Name: "dev-login-orphan", Labels: map[string]string{LabelKey: "dev-login-"}, Created: time.Now()},
		// milik environment lain (prod) di VPS yang sama: tidak disentuh
		{ID: "o2", Name: "prod-login-x", Labels: map[string]string{LabelKey: "prod-login-"}, Created: time.Now()},
	}
	n, err := p.Reap(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reap = %d, %v; mau 1 (hanya yatim milik dev)", n, err)
	}
	if _, ok := f.created["dev-login-live"]; !ok {
		t.Fatal("browser yang sedang dipakai ikut dihapus")
	}
	if len(f.extra) != 1 || f.extra[0].Name != "prod-login-x" {
		t.Fatalf("container prod tersentuh: %+v", f.extra)
	}
}

func TestMemAvailable(t *testing.T) {
	if mb, ok := memAvailableMB(writeMem(t, 546)); !ok || mb != 546 {
		t.Fatalf("memAvailableMB = %d, %v", mb, ok)
	}
	if _, ok := memAvailableMB("/tidak/ada"); ok {
		t.Fatal("file tidak ada harus ok=false")
	}
}

func TestDockerPoolWarmSpare(t *testing.T) {
	f := newFake()
	p := newTestPool(f, 3, writeMem(t, 900))
	p.opt.Warm = 1
	ctx := context.Background()

	p.Refill(ctx)
	if len(p.spares) != 1 || len(f.created) != 1 {
		t.Fatalf("cadangan tidak disiapkan: spares=%d created=%d", len(p.spares), len(f.created))
	}
	spare := p.running[p.spares[0]].name

	b, err := p.Acquire(ctx, "user1")
	if err != nil {
		t.Fatal(err)
	}
	if b.name != spare {
		t.Fatalf("login tidak memakai cadangan hangat: %s, mau %s", b.name, spare)
	}
	// selama user1 login, cadangan baru belum dinyalakan (CPU dipakai layar user1)
	p.Refill(ctx)
	p.mu.Lock()
	if len(p.spares) != 0 || p.warming != 0 {
		t.Fatalf("cadangan dinyalakan saat ada yang login: spares=%d warming=%d", len(p.spares), p.warming)
	}
	p.mu.Unlock()

	// reap tidak menyentuh cadangan maupun browser user1
	if n, _ := p.Reap(ctx); n != 0 {
		t.Fatalf("reap menghapus %d container yang dipakai", n)
	}
	p.Release(ctx, "user1", b)
	if _, ok := f.created[spare]; ok {
		t.Fatal("browser user1 (bekas cadangan) tidak dihapus sesudah selesai")
	}
	// login selesai: cadangan baru dinyalakan di latar
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		n := len(p.spares)
		p.mu.Unlock()
		if n == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.spares) != 1 {
		t.Fatalf("cadangan baru tidak dinyalakan sesudah login selesai: %d", len(p.spares))
	}
}

func TestDockerPoolWaitsForWarmingSpare(t *testing.T) {
	f := newFake()
	p := newTestPool(f, 3, writeMem(t, 900))
	p.opt.Warm = 1
	p.opt.StartTimeout = 5 * time.Second
	gate := make(chan struct{})
	p.ready = func(ctx context.Context, _ *Browser) bool {
		select {
		case <-gate:
			return true
		case <-ctx.Done():
			return false
		}
	}
	ctx := context.Background()

	// cadangan sedang dinyalakan (mis. sesudah user membatalkan login)
	go p.Refill(ctx)
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		w := p.warming
		p.mu.Unlock()
		if w == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	done := make(chan *Browser, 1)
	go func() {
		b, err := p.Acquire(ctx, "user1")
		if err != nil {
			t.Error(err)
		}
		done <- b
	}()
	time.Sleep(100 * time.Millisecond)
	close(gate) // cadangan siap
	b := <-done

	f.mu.Lock()
	n := len(f.created)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("login baru menyalakan Chromium kedua padahal cadangan sedang dinyalakan: %d container", n)
	}
	if b == nil || !strings.Contains(b.name, "warm-") {
		t.Fatalf("login tidak memakai cadangan yang baru siap: %+v", b)
	}
}

func TestDockerPoolRefillBacksOffAfterFailure(t *testing.T) {
	f := newFake()
	p := newTestPool(f, 3, writeMem(t, 900))
	p.opt.Warm = 1
	p.opt.StartTimeout = 50 * time.Millisecond
	p.ready = func(context.Context, *Browser) bool { return false } // tidak pernah siap
	ctx := context.Background()

	p.Refill(ctx)
	f.mu.Lock()
	first := f.starts
	f.mu.Unlock()
	p.Refill(ctx) // langsung lagi: harus menunggu jeda
	f.mu.Lock()
	defer f.mu.Unlock()
	if first != 1 || f.starts != 1 {
		t.Fatalf("cadangan yang gagal dicoba lagi tanpa jeda: %d lalu %d percobaan", first, f.starts)
	}
}
