package aiaccount

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/Bauagg/middleware-skill-ai/internal/clients/loginbrowser"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/apperror"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/cookies"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

const (
	// loginTTL: layar login dibuang bila tidak diselesaikan selama ini.
	loginTTL = 15 * time.Minute
	// jendela login dicek sesering ini; begitu cookie sesi muncul, akun
	// disimpan otomatis setelah jeda singkat (redirect selesai, cookie lengkap)
	loginPoll   = 2 * time.Second
	loginSettle = 4 * time.Second
	// batas waktu menyimpan akun (termasuk cek sesi ke provider)
	loginSaveTimeout = time.Minute
)

// batas browser login disiapkan (container dibuat + Chromium menyala +
// halaman login dibuka) di VPS yang sedang sibuk
const loginStartTimeout = 3 * time.Minute

// batas layar login (WebSocket noVNC) menunggu browser selesai disiapkan.
// Di bawah batas proxy di depannya (Nginx: 60 detik) supaya jawabannya jelas.
const vncReadyWait = 55 * time.Second

// Login yang ditinggal (tab ditutup, halaman dimuat ulang, layar terputus)
// ditutup cepat supaya browsernya tidak memakan RAM/CPU: FE memantau status
// tiap 2 detik dan layar login tersambung terus selama dialog terbuka.
const (
	// tanpa layar tersambung dan tanpa pantauan status; cukup longgar supaya login
	// tidak ditutup saat VPS sesaat macet dan permintaan status FE tertahan
	loginIdleTimeout = 45 * time.Second
	loginNoScreen    = time.Minute      // layar tidak tersambung (lagi) walau status masih dipantau
	loginReapEvery   = 5 * time.Second
)

// LoginMaxAge: browser login yang lebih tua dari ini pasti sudah tidak
// dipakai (login kedaluwarsa + waktu menyimpan), jadi selalu dihapus.
const LoginMaxAge = loginTTL + 5*time.Minute

// Status login lewat browser.
const (
	LoginWaiting = "waiting" // menunggu user login di layar
	LoginSaving  = "saving"  // login terdeteksi, akun sedang disimpan dan dicek
	LoginSaved   = "saved"   // akun tersimpan, jendela login ditutup
	LoginFailed  = "failed"  // gagal menyimpan; lihat Error
)

// LoginView adalah jawaban POST /api/ai/login dan GET /api/ai/login/:id.
type LoginView struct {
	ID string `json:"id"`
	// VNCPath: alamat WebSocket layar browser (noVNC), sudah berisi tiket.
	VNCPath   string    `json:"vnc_path"`
	ExpiresAt time.Time `json:"expires_at"`
	State     string    `json:"state"`
	Account   *Account  `json:"account,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// StartLoginInput adalah body POST /api/ai/login: ProviderID untuk akun baru,
// atau AccountID untuk login ulang akun yang sudah ada.
type StartLoginInput struct {
	ProviderID string `json:"provider_id"`
	AccountID  string `json:"account_id"`
	// Name (opsional) untuk akun baru; kosong = email akun, atau "<provider> N".
	Name string `json:"name" binding:"max=100"`
}

// FinishLoginInput adalah body POST /api/ai/login/:id/finish: menyimpan
// sekarang tanpa menunggu deteksi otomatis.
type FinishLoginInput struct {
	Name string `json:"name" binding:"max=100"`
}

type loginSession struct {
	id, ticket            string
	ready                 chan struct{} // ditutup saat browser siap (atau gagal disiapkan)
	userID, role          string        // yang membuka login; hanya dia yang boleh melihat/menyelesaikannya
	providerID, accountID string
	name                  string
	expires               time.Time

	// dijaga logins.mu
	lastSeen   time.Time             // terakhir FE memantau status atau layar tersambung/terputus
	screens    int                   // layar (WebSocket noVNC) yang sedang tersambung
	lastScreen time.Time             // terakhir layar tersambung atau terputus
	browser    *loginbrowser.Browser // nil selama browser masih disiapkan
	contextID  string
	state      string
	account    *Account
	err        string
}

// logins menyimpan login yang sedang berjalan. Pada mode Docker tiap login
// mendapat browser (container) sendiri, jadi beberapa user bisa login
// bersamaan; pada mode browser bersama (satu layar) hanya satu login sekaligus.
// Satu user hanya punya satu login berjalan: login baru menggantikan yang lama.
// Login yang sudah selesai disimpan sebentar supaya FE bisa membaca hasilnya.
type logins struct {
	pool   loginbrowser.Pool
	mu     sync.Mutex
	active map[string]*loginSession // id login -> sedang berjalan
	done   map[string]*loginSession
}

// SetLoginPool mengganti sumber browser login (bawaan: browser bersama).
func (s *Service) SetLoginPool(p loginbrowser.Pool) { s.logins.pool = p }

func (s *Service) loginPool() loginbrowser.Pool {
	if s.logins.pool == nil {
		s.logins.pool = loginbrowser.NewSharedPool()
	}
	return s.logins.pool
}

// LoginAvailable melaporkan apakah login lewat browser bisa dipakai.
func (s *Service) LoginAvailable(ctx context.Context) bool {
	return s.Enabled() && s.loginPool().Available(ctx)
}

// StartLogin membuka halaman login provider di browser login. User login
// lewat layar noVNC di FE; begitu login berhasil, akun disimpan otomatis dan
// jendelanya ditutup (FE memantau lewat LoginStatus).
func (s *Service) StartLogin(ctx context.Context, in StartLoginInput) (*LoginView, error) {
	if err := s.requireEnabled(); err != nil {
		return nil, err
	}
	user := userctx.From(ctx)
	if user == "" {
		return nil, apperror.NewUnauthorized("identitas user tidak ada")
	}
	providerID := in.ProviderID
	if in.AccountID != "" {
		acc, err := s.owned(ctx, in.AccountID)
		if err != nil {
			return nil, err
		}
		providerID = acc.ProviderID
	}
	if providerID == "" {
		return nil, apperror.NewBadRequest("pilih provider")
	}
	p, _, err := s.provider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if p.Info.Auth != AuthBrowser {
		return nil, apperror.NewBadRequest(p.Name + " tidak memakai login browser: tempel API key")
	}
	if !p.Enabled && in.AccountID == "" {
		return nil, apperror.NewBadRequest("provider " + p.Name + " sedang dimatikan admin")
	}
	loginURL := p.LoginURL
	if loginURL == "" {
		loginURL = p.Info.LoginURL
	}
	pool := s.loginPool()
	if pool.Shared() && s.otherUserLogin(user) {
		return nil, apperror.NewConflict("browser login sedang dipakai user lain; coba lagi beberapa menit lagi")
	}
	// login lama user ini ditutup dulu, supaya browsernya tidak ikut memakan slot
	s.cancelUserLogins(ctx, user, "")

	now := time.Now()
	ls := &loginSession{id: randomHex(12), ticket: randomHex(24), ready: make(chan struct{}), lastSeen: now, lastScreen: now,
		userID: user, role: userctx.Role(ctx), providerID: p.ID, accountID: in.AccountID,
		name: strings.TrimSpace(in.Name), expires: time.Now().Add(loginTTL), state: LoginWaiting}
	if pool.Shared() {
		// browser bersama sudah menyala: siapkan langsung supaya error terlihat di jawaban ini
		if err := s.prepareLogin(ctx, ls, loginURL); err != nil {
			return nil, err
		}
	}
	s.logins.mu.Lock()
	if s.logins.active == nil {
		s.logins.active = map[string]*loginSession{}
	}
	s.logins.active[ls.id] = ls
	s.logins.mu.Unlock()
	// login lain user ini yang dimulai bersamaan (dua klik cepat) ikut ditutup
	s.cancelUserLogins(ctx, user, ls.id)
	time.AfterFunc(loginTTL, func() { s.expireLogin(ls.id) })
	go s.reapAbandoned(ls)

	if pool.Shared() {
		go s.watchLogin(ls, p)
	} else {
		// Browser per user butuh waktu menyala (container + Chromium), di VPS yang
		// sibuk bisa lebih dari batas tunggu FE/Luma. Jadi jawaban dikirim sekarang;
		// layar login (VNC) menunggu sampai browser siap, dan FE memantau
		// keadaannya lewat GET /api/ai/login/:id seperti biasa.
		go func() {
			sctx, cancel := context.WithTimeout(context.Background(), loginStartTimeout)
			defer cancel()
			if err := s.prepareLogin(sctx, ls, loginURL); err != nil {
				s.failLogin(ls, err)
				return
			}
			s.watchLogin(ls, p)
		}()
	}

	return s.view(ls), nil
}

// prepareLogin menyiapkan browser untuk login ini dan membuka halaman login
// provider di dalamnya. Bila login sudah dibatalkan/diganti saat browser selesai
// disiapkan, browsernya langsung dibereskan.
func (s *Service) prepareLogin(ctx context.Context, ls *loginSession, loginURL string) error {
	var once sync.Once
	screenReady := func() { once.Do(func() { close(ls.ready) }) }
	defer screenReady() // gagal: layar yang menunggu langsung dilepas
	pool := s.loginPool()
	start := time.Now()
	browser, err := pool.Acquire(ctx, ls.id)
	if err != nil {
		var full *loginbrowser.FullError
		switch {
		case errors.As(err, &full), errors.Is(err, loginbrowser.ErrLowMemory):
			return apperror.NewConflict(err.Error())
		case errors.Is(err, loginbrowser.ErrBrowserDown):
			return apperror.NewBadRequest(err.Error())
		}
		logger.Warn("browser login gagal disiapkan", zap.String("login", ls.id), zap.Duration("lama", time.Since(start)), zap.Error(err))
		return apperror.NewBadRequest(err.Error())
	}
	// Layar (VNC) boleh tersambung begitu container browser siap, jadi user
	// melihat halaman login dimuat. Di VPS kecil membuka halaman pertama bisa
	// makan puluhan detik; kalau layar baru dilepas sesudahnya, layar FE
	// keburu menyerah (vncReadyWait) dan user melihat "layar login terputus".
	if !pool.Shared() {
		s.logins.mu.Lock()
		ls.browser = browser
		ls.lastScreen = time.Now()
		s.logins.mu.Unlock()
		screenReady()
	}
	contextID, err := browser.StartLogin(ctx, loginURL)
	if err != nil {
		pool.Release(ctx, ls.id, browser)
		logger.Warn("halaman login gagal dibuka di browser login", zap.String("login", ls.id), zap.Error(err))
		if errors.Is(err, loginbrowser.ErrBrowserDown) {
			return apperror.NewBadRequest(err.Error())
		}
		return apperror.NewBadRequest("halaman login gagal dibuka: " + err.Error())
	}
	s.logins.mu.Lock()
	ls.browser, ls.contextID = browser, contextID
	ls.lastScreen = time.Now() // waktu tunggu layar dihitung sejak browser siap
	_, active := s.logins.active[ls.id]
	s.logins.mu.Unlock()
	if !active && !pool.Shared() {
		// dibatalkan/diganti/kedaluwarsa selama browser menyala
		pool.Release(ctx, ls.id, browser)
		return nil
	}
	logger.Info("browser login siap", zap.String("login", ls.id), zap.Duration("lama", time.Since(start)))
	return nil
}

// failLogin menandai login gagal (browser tidak bisa disiapkan) supaya FE
// menampilkan pesannya, lalu membereskan sisanya.
func (s *Service) failLogin(ls *loginSession, err error) {
	s.logins.mu.Lock()
	if s.logins.active[ls.id] != ls {
		s.logins.mu.Unlock()
		return // sudah dibatalkan
	}
	ls.state, ls.err = LoginFailed, err.Error()
	if s.logins.done == nil {
		s.logins.done = map[string]*loginSession{}
	}
	s.logins.done[ls.id] = ls
	s.logins.mu.Unlock()
	s.endLogin(context.Background(), ls)
}

// watchLogin memantau jendela login sampai cookie sesi provider muncul, lalu
// menyimpan akunnya. Berhenti bila login dibatalkan, diganti, atau kedaluwarsa.
func (s *Service) watchLogin(ls *loginSession, p *Provider) {
	t := time.NewTicker(loginPoll)
	defer t.Stop()
	for range t.C {
		s.logins.mu.Lock()
		active := s.logins.active[ls.id] == ls && ls.state == LoginWaiting
		s.logins.mu.Unlock()
		if !active || time.Now().After(ls.expires) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s.logins.mu.Lock()
		browser, contextID := ls.browser, ls.contextID
		s.logins.mu.Unlock()
		if browser == nil {
			cancel()
			return
		}
		got, err := browser.Cookies(ctx, contextID, p.Info.CookieDomains)
		// tab baru yang dibuka user (Ctrl+T/Ctrl+N) ditutup: layar hanya untuk login
		if n, _ := browser.CloseStrayTabs(ctx, contextID); n > 0 {
			logger.Info("tab tambahan di browser login ditutup", zap.String("login", ls.id), zap.Int("jumlah", n))
		}
		cancel()
		if err != nil || !cookies.HasAny(got, p.Info.SessionCookies) {
			continue // belum login (atau DevTools sesaat tidak menjawab)
		}
		time.Sleep(loginSettle)
		_, _ = s.saveLogin(ls, "")
		return
	}
}

// LoginStatus mengembalikan keadaan login: menunggu, sedang menyimpan,
// tersimpan (beserta akunnya), atau gagal.
func (s *Service) LoginStatus(ctx context.Context, loginID string) (*LoginView, error) {
	s.logins.mu.Lock()
	ls := s.logins.active[loginID]
	if ls == nil {
		ls = s.logins.done[loginID]
	}
	s.logins.mu.Unlock()
	if ls == nil || ls.userID != userctx.From(ctx) {
		return nil, apperror.NewNotFound("sesi login tidak ditemukan atau kedaluwarsa: mulai login lagi")
	}
	s.logins.mu.Lock()
	ls.lastSeen = time.Now()
	s.logins.mu.Unlock()
	return s.view(ls), nil
}

func (s *Service) view(ls *loginSession) *LoginView {
	s.logins.mu.Lock()
	defer s.logins.mu.Unlock()
	return &LoginView{ID: ls.id, VNCPath: "/api/ai/login/vnc?ticket=" + ls.ticket, ExpiresAt: ls.expires,
		State: ls.state, Account: ls.account, Error: ls.err}
}

// FinishLogin menyimpan sesi sekarang juga, tanpa menunggu deteksi otomatis.
func (s *Service) FinishLogin(ctx context.Context, loginID string, in FinishLoginInput) (*Account, error) {
	ls, err := s.loginByID(ctx, loginID)
	if err != nil {
		return nil, err
	}
	return s.saveLogin(ls, strings.TrimSpace(in.Name))
}

// saveLogin mengambil cookie dari jendela login, menyimpannya sebagai akun
// baru (atau cookie baru akun yang login ulang), lalu menutup jendelanya.
// Hanya satu penyimpanan per login (deteksi otomatis atau tombol Selesai).
func (s *Service) saveLogin(ls *loginSession, name string) (*Account, error) {
	s.logins.mu.Lock()
	if ls.browser == nil {
		s.logins.mu.Unlock()
		return nil, apperror.NewBadRequest("browser login masih disiapkan: tunggu layar login muncul")
	}
	if ls.state != LoginWaiting {
		s.logins.mu.Unlock()
		return nil, apperror.NewConflict("login ini sedang/sudah disimpan")
	}
	ls.state = LoginSaving
	s.logins.mu.Unlock()

	// identitas pembuka login, karena penyimpanan otomatis berjalan di luar request
	ctx := userctx.WithRole(userctx.With(context.Background(), ls.userID), ls.role)
	ctx, cancel := context.WithTimeout(ctx, loginSaveTimeout)
	defer cancel()

	acc, err := s.storeLogin(ctx, ls, name)
	if errors.Is(err, errNotLoggedIn) {
		s.logins.mu.Lock()
		ls.state = LoginWaiting // belum login: tetap menunggu
		s.logins.mu.Unlock()
		return nil, apperror.NewBadRequest(err.Error())
	}

	s.logins.mu.Lock()
	if err != nil {
		ls.state, ls.err = LoginFailed, err.Error()
	} else {
		ls.state, ls.account = LoginSaved, acc
	}
	if s.logins.done == nil {
		s.logins.done = map[string]*loginSession{}
	}
	for id, old := range s.logins.done {
		if time.Now().After(old.expires) {
			delete(s.logins.done, id)
		}
	}
	s.logins.done[ls.id] = ls
	s.logins.mu.Unlock()
	s.endLogin(ctx, ls)

	if err != nil {
		logger.Warn("simpan login akun AI gagal", zap.Error(err))
		return nil, err
	}
	logger.Info("login akun AI lewat browser selesai", zap.String("account", acc.Name), zap.String("status", acc.Status))
	return acc, nil
}

var errNotLoggedIn = errors.New("belum login: selesaikan login di layar sampai halaman provider terbuka")

func (s *Service) storeLogin(ctx context.Context, ls *loginSession, name string) (*Account, error) {
	p, _, err := s.provider(ctx, ls.providerID)
	if err != nil {
		return nil, err
	}
	s.logins.mu.Lock()
	browser, contextID := ls.browser, ls.contextID
	s.logins.mu.Unlock()
	got, err := browser.Cookies(ctx, contextID, p.Info.CookieDomains)
	if err != nil {
		return nil, err
	}
	if !cookies.HasAny(got, p.Info.SessionCookies) {
		return nil, errNotLoggedIn
	}
	// Sesi sudah diambil: browser per user langsung dihapus (dan cadangan
	// disiapkan lagi) tanpa menunggu akun selesai dicek, yang bisa makan waktu.
	if pool := s.loginPool(); !pool.Shared() {
		pool.Release(ctx, ls.id, browser)
	}
	raw, _ := json.Marshal(got)
	c := string(raw)
	if ls.accountID != "" {
		return s.UpdateAccount(ctx, ls.accountID, UpdateAccountInput{Cookies: &c})
	}

	if name == "" {
		name = ls.name
	}
	named := name != ""
	if !named {
		name = p.Name + " 1"
	}
	acc, err := s.CreateAccount(ctx, CreateAccountInput{ProviderID: p.ID, Name: s.uniqueName(ctx, p.ID, name), Cookies: c})
	if err != nil || named {
		return acc, err
	}
	// tanpa nama dari user: pakai email akun bila provider menyebutkannya
	if e, ok := s.cachedSession(acc.ID).(emailer); ok && e.Email() != "" {
		n := s.uniqueName(ctx, p.ID, e.Email())
		if renamed, err := s.UpdateAccount(ctx, acc.ID, UpdateAccountInput{Name: &n}); err == nil {
			acc = renamed
		}
	}
	return acc, nil
}

// uniqueName mengembalikan nama yang belum dipakai akun user ini di provider
// ini: "nama", lalu "nama (2)", ... ("<provider> 1" menjadi "<provider> 2", ...).
func (s *Service) uniqueName(ctx context.Context, providerID, name string) string {
	accs, err := s.repo.Accounts(ctx, userctx.From(ctx))
	if err != nil {
		return name
	}
	taken := map[string]bool{}
	for _, a := range accs {
		if a.ProviderID == providerID {
			taken[a.Name] = true
		}
	}
	if !taken[name] {
		return name
	}
	base, numbered := strings.CutSuffix(name, " 1")
	for i := 2; ; i++ {
		n := name + " (" + strconv.Itoa(i) + ")"
		if numbered {
			n = base + " " + strconv.Itoa(i)
		}
		if !taken[n] {
			return n
		}
	}
}

func (s *Service) cachedSession(id string) Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id].sess
}

// CancelLogin menutup jendela login tanpa menyimpan apa pun. Login yang sudah
// terdeteksi dan sedang disimpan dibiarkan selesai.
func (s *Service) CancelLogin(ctx context.Context, loginID string) error {
	ls, err := s.loginByID(ctx, loginID)
	if err != nil {
		return nil // sudah selesai, tersimpan, atau kedaluwarsa
	}
	s.logins.mu.Lock()
	saving := ls.state == LoginSaving
	s.logins.mu.Unlock()
	if !saving {
		s.endLogin(ctx, ls)
	}
	return nil
}

// ScreenOpened dan ScreenClosed dipanggil controller selama WebSocket layar
// login tersambung; layar yang ditinggal membuat login ditutup (reapAbandoned).
func (s *Service) ScreenOpened(ticket string) {
	s.touchScreen(ticket, 1)
}

// ScreenClosed lihat ScreenOpened.
func (s *Service) ScreenClosed(ticket string) {
	s.touchScreen(ticket, -1)
}

func (s *Service) touchScreen(ticket string, delta int) {
	s.logins.mu.Lock()
	defer s.logins.mu.Unlock()
	for _, ls := range s.logins.active {
		if subtle.ConstantTimeCompare([]byte(ls.ticket), []byte(ticket)) == 1 {
			ls.screens += delta
			if ls.screens < 0 {
				ls.screens = 0
			}
			ls.lastSeen, ls.lastScreen = time.Now(), time.Now()
		}
	}
}

// reapAbandoned menutup login yang ditinggal user (tab ditutup, halaman dimuat
// ulang, dialog ditutup tanpa Batal, layar terputus), supaya browsernya
// langsung dimatikan dan tidak memakan RAM/CPU sampai kedaluwarsa.
func (s *Service) reapAbandoned(ls *loginSession) {
	t := time.NewTicker(loginReapEvery)
	defer t.Stop()
	for range t.C {
		s.logins.mu.Lock()
		if s.logins.active[ls.id] != ls {
			s.logins.mu.Unlock()
			return
		}
		waiting := ls.state == LoginWaiting
		noScreen := ls.screens == 0
		starting := ls.browser == nil
		idle := time.Since(ls.lastSeen)
		screenGone := time.Since(ls.lastScreen)
		s.logins.mu.Unlock()
		if !waiting || !noScreen {
			continue
		}
		if idle > loginIdleTimeout || (!starting && screenGone > loginNoScreen) {
			logger.Info("login ditinggal, browser login ditutup", zap.String("login", ls.id),
				zap.Duration("tanpa_pantauan", idle), zap.Duration("tanpa_layar", screenGone))
			s.endLogin(context.Background(), ls)
			return
		}
	}
}

// VNCAddr memeriksa tiket layar login dan mengembalikan alamat websockify.
func (s *Service) VNCAddr(ctx context.Context, ticket string) (string, bool) {
	if ticket == "" {
		return "", false
	}
	var found *loginSession
	s.logins.mu.Lock()
	for _, ls := range s.logins.active {
		if subtle.ConstantTimeCompare([]byte(ls.ticket), []byte(ticket)) == 1 {
			found = ls
		}
	}
	s.logins.mu.Unlock()
	if found == nil || time.Now().After(found.expires) {
		return "", false
	}
	// browser per user mungkin masih menyala: layar menunggu sebentar
	wait := time.NewTimer(vncReadyWait)
	defer wait.Stop()
	select {
	case <-found.ready:
	case <-wait.C:
		return "", false
	case <-ctx.Done():
		return "", false
	}
	s.logins.mu.Lock()
	browser := found.browser
	_, active := s.logins.active[found.id]
	s.logins.mu.Unlock()
	if browser == nil || !active {
		return "", false
	}
	return browser.VNCAddr(ctx), true
}

func (s *Service) loginByID(ctx context.Context, id string) (*loginSession, error) {
	s.logins.mu.Lock()
	defer s.logins.mu.Unlock()
	ls := s.logins.active[id]
	if ls == nil || ls.userID != userctx.From(ctx) || time.Now().After(ls.expires) {
		return nil, apperror.NewNotFound("sesi login tidak ditemukan atau kedaluwarsa: mulai login lagi")
	}
	return ls, nil
}

// endLogin menutup login: jendela login dibuang (browser bersama) atau
// container browsernya dihapus (mode Docker), jadi cookie sesi itu tidak
// tertinggal di browser mana pun. Aman dipanggil lebih dari sekali.
func (s *Service) endLogin(ctx context.Context, ls *loginSession) {
	s.logins.mu.Lock()
	if s.logins.active[ls.id] != ls {
		s.logins.mu.Unlock()
		return // sudah ditutup
	}
	delete(s.logins.active, ls.id)
	s.logins.mu.Unlock()
	s.logins.mu.Lock()
	browser, contextID := ls.browser, ls.contextID
	s.logins.mu.Unlock()
	pool := s.loginPool()
	if pool.Shared() {
		if browser != nil {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if err := browser.Dispose(dctx, contextID); err != nil {
				logger.Warn("tutup jendela login gagal", zap.Error(err))
			}
			cancel()
		}
		return
	}
	// browser yang masih menyala dibereskan oleh prepareLogin begitu siap;
	// Release di sini menghapus container yang sudah ada dan slotnya
	pool.Release(ctx, ls.id, browser)
}

// cancelUserLogins menutup login user ini yang masih menunggu, kecuali keep.
// Login yang sedang disimpan dibiarkan selesai.
func (s *Service) cancelUserLogins(ctx context.Context, user, keep string) {
	var old []*loginSession
	s.logins.mu.Lock()
	for id, ls := range s.logins.active {
		if ls.userID == user && id != keep && ls.state != LoginSaving {
			old = append(old, ls)
		}
	}
	s.logins.mu.Unlock()
	for _, ls := range old {
		s.endLogin(ctx, ls)
	}
}

// otherUserLogin melaporkan apakah user lain sedang memakai browser bersama.
func (s *Service) otherUserLogin(user string) bool {
	s.logins.mu.Lock()
	defer s.logins.mu.Unlock()
	for _, ls := range s.logins.active {
		if ls.userID != user && time.Now().Before(ls.expires) {
			return true
		}
	}
	return false
}

func (s *Service) expireLogin(id string) {
	if ls, err := s.loginByIDAny(id); err == nil {
		s.endLogin(context.Background(), ls)
	}
}

// loginByIDAny seperti loginByID tetapi tanpa memeriksa kedaluwarsa.
func (s *Service) loginByIDAny(id string) (*loginSession, error) {
	s.logins.mu.Lock()
	defer s.logins.mu.Unlock()
	if ls := s.logins.active[id]; ls != nil {
		return ls, nil
	}
	return nil, errors.New("tidak ada")
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
