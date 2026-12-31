package loginbrowser

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
)

// Pool memberi browser untuk satu sesi login, lalu membereskannya sesudah
// sesi selesai.
type Pool interface {
	// Acquire menyiapkan browser untuk sesi login id. Browser sudah siap
	// menerima perintah DevTools saat dikembalikan.
	Acquire(ctx context.Context, id string) (*Browser, error)
	// Release membereskan browser sesi id (container dihapus pada mode Docker).
	Release(ctx context.Context, id string, b *Browser)
	// Available melaporkan apakah login lewat browser bisa dipakai.
	Available(ctx context.Context) bool
	// Shared: true bila semua sesi memakai satu layar yang sama, jadi hanya
	// satu login boleh berjalan sekaligus.
	Shared() bool
}

// ---------------------------------------------------------------------------
// mode lama: satu browser bersama (service login-browser yang selalu menyala)
// ---------------------------------------------------------------------------

type sharedPool struct{ b *Browser }

// NewSharedPool memakai satu browser login bersama untuk semua sesi. Dipakai
// saat middleware dijalankan lewat go run di laptop (browser dari
// docker-compose.local.yml) atau bila Docker API tidak diisi.
func NewSharedPool() Pool { return sharedPool{b: NewShared()} }

func (p sharedPool) Acquire(ctx context.Context, _ string) (*Browser, error) {
	if !p.b.Available(ctx) {
		return nil, ErrBrowserDown
	}
	return p.b, nil
}

func (p sharedPool) Release(ctx context.Context, _ string, _ *Browser) {}

func (p sharedPool) Available(ctx context.Context) bool { return p.b.Available(ctx) }

func (p sharedPool) Shared() bool { return true }

// ---------------------------------------------------------------------------
// mode Docker: satu container browser per sesi login, hidup hanya saat dipakai
// ---------------------------------------------------------------------------

// Containers adalah bagian Docker API yang dibutuhkan; clients.Docker
// memenuhinya.
type Containers interface {
	Create(ctx context.Context, s clients.ContainerSpec) (string, error)
	Start(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	List(ctx context.Context, label string) ([]clients.ContainerInfo, error)
	Ping(ctx context.Context) error
}

// LabelKey menandai container browser login; nilainya awalan nama container,
// jadi dev dan prod di satu VPS hanya membereskan miliknya sendiri.
const LabelKey = "middleware-skill-ai.login-browser"

// FullError berarti semua slot browser login sedang dipakai.
type FullError struct{ Used, Max int }

func (e *FullError) Error() string {
	return fmt.Sprintf("semua browser login sedang dipakai (%d dari %d); coba lagi beberapa menit lagi", e.Used, e.Max)
}

// ErrLowMemory berarti memori server tidak cukup untuk membuka browser baru.
var ErrLowMemory = errors.New("memori server sedang penuh, jadi browser login belum bisa dibuka; coba lagi beberapa menit lagi")

// DockerOptions mengatur container browser login.
type DockerOptions struct {
	Image        string        // image browser login (docker/login-browser)
	Network      string        // network khusus browser login; middleware ikut tersambung
	Prefix       string        // awalan nama container, mis. middleware-skill-ai-dev-login-
	AllowHost    string        // nama middleware di network itu; hanya alamat ini yang boleh membuka DevTools/VNC
	Max          int           // browser login sekaligus
	MemoryMB     int64         // batas memori per container
	MinFreeMB    int64         // memori tersedia server minimal untuk membuka browser baru
	StartTimeout time.Duration // batas container siap menerima DevTools
	MaxAge       time.Duration // container lebih tua dari ini selalu dihapus (sesi yang tertinggal)
}

type dockerPool struct {
	d   Containers
	opt DockerOptions

	mu      sync.Mutex
	running map[string]time.Time // id sesi -> dibuat

	memInfo string                                     // file meminfo (diganti di tes)
	ready   func(ctx context.Context, b *Browser) bool // browser siap menerima DevTools (diganti di tes)
}

// NewDockerPool membuat browser login per sesi lewat Docker API.
func NewDockerPool(d Containers, opt DockerOptions) Pool {
	if opt.Max < 1 {
		opt.Max = 1
	}
	if opt.StartTimeout <= 0 {
		opt.StartTimeout = time.Minute
	}
	return &dockerPool{d: d, opt: opt, running: map[string]time.Time{}, memInfo: "/proc/meminfo",
		ready: func(ctx context.Context, b *Browser) bool { return b.Available(ctx) }}
}

func (p *dockerPool) Shared() bool { return false }

func (p *dockerPool) Available(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return p.d.Ping(ctx) == nil
}

func (p *dockerPool) name(id string) string { return p.opt.Prefix + id }

func (p *dockerPool) label() string { return LabelKey + "=" + p.opt.Prefix }

func (p *dockerPool) Acquire(ctx context.Context, id string) (*Browser, error) {
	p.mu.Lock()
	if n := len(p.running); n >= p.opt.Max {
		p.mu.Unlock()
		return nil, &FullError{Used: n, Max: p.opt.Max}
	}
	if free, ok := memAvailableMB(p.memInfo); ok && free < p.opt.MinFreeMB {
		p.mu.Unlock()
		return nil, ErrLowMemory
	}
	p.running[id] = time.Now() // slot dipesan sebelum container dibuat
	p.mu.Unlock()

	b, err := p.start(ctx, id)
	if err != nil {
		p.Release(context.WithoutCancel(ctx), id, nil)
		return nil, err
	}
	return b, nil
}

func (p *dockerPool) start(ctx context.Context, id string) (*Browser, error) {
	name := p.name(id)
	_ = p.d.Remove(ctx, name) // sisa dengan nama sama (hampir mustahil, id acak)
	cid, err := p.d.Create(ctx, clients.ContainerSpec{
		Name:      name,
		Image:     p.opt.Image,
		Env:       []string{"ALLOW_HOST=" + p.opt.AllowHost},
		Labels:    map[string]string{LabelKey: p.opt.Prefix},
		Network:   p.opt.Network,
		MemoryMB:  p.opt.MemoryMB,
		CPUs:      1,
		ShmMB:     256,
		NoRestart: true,
		PidsLimit: 1024, // Chromium memakai banyak thread
	})
	if err != nil {
		return nil, fmt.Errorf("browser login tidak bisa dibuat: %w", err)
	}
	if err := p.d.Start(ctx, cid); err != nil {
		return nil, fmt.Errorf("browser login tidak bisa dijalankan: %w", err)
	}
	b := &Browser{name: name}
	ctx, cancel := context.WithTimeout(ctx, p.opt.StartTimeout)
	defer cancel()
	for {
		if p.ready(ctx, b) {
			return b, nil
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("browser login tidak siap tepat waktu (server sedang sibuk); coba lagi")
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (p *dockerPool) Release(ctx context.Context, id string, _ *Browser) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = p.d.Remove(ctx, p.name(id))
	p.mu.Lock()
	delete(p.running, id)
	p.mu.Unlock()
}

// Reap menghapus container browser login milik environment ini yang tidak
// dipakai sesi mana pun (tertinggal sesudah middleware restart), atau yang
// lebih tua dari MaxAge. Mengembalikan jumlah yang dihapus.
func (p *dockerPool) Reap(ctx context.Context) (int, error) {
	rows, err := p.d.List(ctx, p.label())
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, c := range rows {
		id, ok := strings.CutPrefix(c.Name, p.opt.Prefix)
		if !ok || c.Labels[LabelKey] != p.opt.Prefix {
			continue
		}
		p.mu.Lock()
		_, active := p.running[id]
		p.mu.Unlock()
		old := p.opt.MaxAge > 0 && time.Since(c.Created) > p.opt.MaxAge
		if active && !old {
			continue
		}
		if err := p.d.Remove(ctx, c.ID); err == nil {
			removed++
		}
		if active {
			p.mu.Lock()
			delete(p.running, id)
			p.mu.Unlock()
		}
	}
	return removed, nil
}

// Reaper dipenuhi pool yang perlu dibersihkan berkala.
type Reaper interface {
	Reap(ctx context.Context) (int, error)
}

// memAvailableMB membaca MemAvailable dari /proc/meminfo (di container berisi
// angka milik server). ok=false bila tidak bisa dibaca.
func memAvailableMB(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, found := strings.CutPrefix(sc.Text(), "MemAvailable:")
		if !found {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, false
		}
		return kb / 1024, true
	}
	return 0, false
}
