package loginbrowser

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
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

// refillBackoff: jeda sebelum mencoba menyalakan cadangan lagi sesudah gagal.
const refillBackoff = 10 * time.Minute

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
	Warm         int           // cadangan hangat yang disiapkan lebih dulu (0 = tidak ada)
}

type dockerPool struct {
	d   Containers
	opt DockerOptions

	mu      sync.Mutex
	running map[string]*slot // id sesi (atau "warm-..." untuk cadangan) -> container
	spares  []string         // kunci cadangan yang sudah siap, terlama dulu
	warming int              // cadangan yang sedang dinyalakan
	// refillPause: cadangan tidak dinyalakan sebelum waktu ini (sesudah gagal)
	refillPause time.Time

	memInfo string                                     // file meminfo (diganti di tes)
	ready   func(ctx context.Context, b *Browser) bool // browser siap menerima DevTools (diganti di tes)
}

type slot struct {
	name    string
	created time.Time
	b       *Browser // nil selama masih dinyalakan
}

// NewDockerPool membuat browser login per sesi lewat Docker API.
func NewDockerPool(d Containers, opt DockerOptions) Pool {
	if opt.Max < 1 {
		opt.Max = 1
	}
	if opt.StartTimeout <= 0 {
		opt.StartTimeout = time.Minute
	}
	if opt.Warm < 0 {
		opt.Warm = 0
	}
	return &dockerPool{d: d, opt: opt, running: map[string]*slot{}, memInfo: "/proc/meminfo",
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

// roomLocked: masih ada slot dan memori untuk satu browser lagi (p.mu dipegang).
func (p *dockerPool) roomLocked() error {
	if n := len(p.running); n >= p.opt.Max {
		return &FullError{Used: n, Max: p.opt.Max}
	}
	if free, ok := memAvailableMB(p.memInfo); ok && free < p.opt.MinFreeMB {
		return ErrLowMemory
	}
	return nil
}

func (p *dockerPool) Acquire(ctx context.Context, id string) (*Browser, error) {
	p.mu.Lock()
	// Cadangan sedang dinyalakan (mis. user baru membatalkan login dan langsung
	// mencoba lagi): tunggu cadangan itu, jangan menyalakan Chromium kedua yang
	// berebut CPU dengannya.
	for len(p.spares) == 0 && p.warming > 0 {
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		p.mu.Lock()
	}
	// cadangan yang sudah hangat: layar login langsung siap
	if len(p.spares) > 0 {
		key := p.spares[0]
		p.spares = p.spares[1:]
		s := p.running[key]
		delete(p.running, key)
		p.running[id] = s
		p.mu.Unlock()
		return s.b, nil
	}
	if err := p.roomLocked(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	p.running[id] = &slot{name: p.name(id), created: time.Now()} // slot dipesan sebelum container dibuat
	p.mu.Unlock()

	b, err := p.start(ctx, p.name(id))
	if err != nil {
		p.Release(context.WithoutCancel(ctx), id, nil)
		return nil, err
	}
	p.mu.Lock()
	if s := p.running[id]; s != nil {
		s.b = b
	}
	p.mu.Unlock()
	return b, nil
}

// Refill menyalakan cadangan hangat sampai sejumlah DockerOptions.Warm, selama
// slot dan memori masih cukup. Aman dipanggil kapan saja.
func (p *dockerPool) Refill(ctx context.Context) {
	if p.opt.Warm == 0 {
		return
	}
	p.mu.Lock()
	// cadangan baru dinyalakan saat tidak ada yang sedang login: menyalakan
	// Chromium membuat CPU VPS kecil penuh, dan itu memperlambat layar login
	// user yang sedang berjalan. Dipanggil lagi saat login selesai dan tiap menit.
	if len(p.spares)+p.warming >= p.opt.Warm || p.inUseLocked() || time.Now().Before(p.refillPause) || p.roomLocked() != nil {
		p.mu.Unlock()
		return
	}
	key := "warm-" + randomID()
	p.running[key] = &slot{name: p.name(key), created: time.Now()}
	p.warming++
	p.mu.Unlock()

	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.opt.StartTimeout+time.Minute)
	defer cancel()
	b, err := p.start(sctx, p.name(key))

	p.mu.Lock()
	p.warming--
	s := p.running[key]
	if err != nil || s == nil {
		delete(p.running, key)
		if err != nil {
			// gagal menyala (biasanya VPS sedang penuh): jangan langsung mencoba
			// lagi tiap menit, itu membuat VPS makin macet
			p.refillPause = time.Now().Add(refillBackoff)
			logger.Warn("cadangan browser login gagal menyala, dicoba lagi nanti", zap.Duration("jeda", refillBackoff), zap.Error(err))
		}
		p.mu.Unlock()
		_ = p.d.Remove(sctx, p.name(key))
		return
	}
	s.b = b
	p.spares = append(p.spares, key)
	p.mu.Unlock()
}

func (p *dockerPool) start(ctx context.Context, name string) (*Browser, error) {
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
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, p.opt.StartTimeout)
	defer cancel()
	lastCheck := time.Now()
	for {
		if p.ready(ctx, b) {
			if d := time.Since(started); d > 30*time.Second {
				logger.Warn("browser login lambat siap", zap.String("container", name), zap.Duration("lama", d))
			} else {
				logger.Info("browser login siap", zap.String("container", name), zap.Duration("lama", d))
			}
			return b, nil
		}
		// container yang sudah berhenti (mis. entrypoint gagal) tidak akan
		// pernah siap: laporkan sekarang, jangan tunggu sampai batas waktu
		if time.Since(lastCheck) >= 3*time.Second {
			lastCheck = time.Now()
			if st := p.state(cid); st != nil && !st.Running {
				p.logTail(cid, name, "berhenti sebelum siap")
				return nil, fmt.Errorf("browser login berhenti sebelum siap (status %s, kode %d); coba lagi", st.Status, st.ExitCode)
			}
		}
		select {
		case <-ctx.Done():
			p.logTail(cid, name, "tidak siap tepat waktu")
			return nil, errors.New("browser login tidak siap tepat waktu (server sedang sibuk); coba lagi")
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// state membaca status container bila client Docker mendukungnya.
func (p *dockerPool) state(id string) *clients.ContainerState {
	in, ok := p.d.(interface {
		Inspect(ctx context.Context, id string) (*clients.ContainerState, error)
	})
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := in.Inspect(ctx, id)
	if err != nil {
		return nil
	}
	return st
}

// Release menghapus container browser sesi id, langsung (tanpa menunggu
// Chromium berhenti), lalu melepas slotnya.
func (p *dockerPool) Release(ctx context.Context, id string, _ *Browser) {
	p.mu.Lock()
	name := p.name(id)
	if s := p.running[id]; s != nil {
		name = s.name
	}
	delete(p.running, id)
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = p.d.Remove(ctx, name)
	go p.Refill(context.Background())
}

// inUseLocked: ada login yang sedang memakai (atau menyalakan) browser.
func (p *dockerPool) inUseLocked() bool {
	for key := range p.running {
		if !strings.HasPrefix(key, "warm-") {
			return true
		}
	}
	return false
}

// Reap menghapus container browser login milik environment ini yang tidak
// dipakai sesi mana pun (tertinggal sesudah middleware restart), atau yang
// lebih tua dari MaxAge (cadangan hangat tidak dihitung umurnya). Mengembalikan
// jumlah yang dihapus.
func (p *dockerPool) Reap(ctx context.Context) (int, error) {
	rows, err := p.d.List(ctx, p.label())
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, c := range rows {
		if !strings.HasPrefix(c.Name, p.opt.Prefix) || c.Labels[LabelKey] != p.opt.Prefix {
			continue
		}
		p.mu.Lock()
		key, spare := "", false
		for k, s := range p.running {
			if s.name == c.Name {
				key = k
			}
		}
		for _, k := range p.spares {
			if k == key {
				spare = true
			}
		}
		p.mu.Unlock()
		old := !spare && p.opt.MaxAge > 0 && time.Since(c.Created) > p.opt.MaxAge
		if key != "" && !old {
			continue
		}
		if err := p.d.Remove(ctx, c.ID); err == nil {
			removed++
		}
		if key != "" {
			p.mu.Lock()
			delete(p.running, key)
			p.mu.Unlock()
		}
	}
	return removed, nil
}

// logTail mencatat baris terakhir log container yang gagal siap, untuk mencari
// penyebabnya (container dihapus sesudah ini, jadi lognya ikut hilang).
func (p *dockerPool) logTail(id, name, why string) {
	fields := []zap.Field{zap.String("container", name), zap.String("sebab", why)}
	if st := p.state(id); st != nil {
		fields = append(fields, zap.String("status", st.Status), zap.Int("kode_keluar", st.ExitCode))
	}
	l, ok := p.d.(interface {
		Logs(ctx context.Context, id string, tail int) (string, error)
	})
	if ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := l.Logs(ctx, id, 40)
		cancel()
		if err != nil {
			fields = append(fields, zap.String("log_gagal", err.Error()))
		} else {
			fields = append(fields, zap.String("log", out))
		}
	}
	logger.Warn("log browser login yang tidak siap", fields...)
}

func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Reaper dipenuhi pool yang perlu dibersihkan berkala.
type Reaper interface {
	Reap(ctx context.Context) (int, error)
}

// Warmer dipenuhi pool yang bisa menyiapkan browser cadangan.
type Warmer interface {
	Refill(ctx context.Context)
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
