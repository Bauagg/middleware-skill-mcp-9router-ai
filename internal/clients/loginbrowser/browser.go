// Package loginbrowser mengendalikan Chromium di container browser login
// (docker/login-browser): user login ke situs AI lewat layar noVNC di FE, lalu
// middleware mengambil cookie sesinya.
package loginbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Port di dalam container browser login (docker/login-browser).
const (
	sharedHost = "login-browser" // nama service browser bersama (mode lama, satu layar)
	cdpPort    = 9333            // DevTools
	vncPort    = 6090            // websockify untuk noVNC
)

// cdpCallTimeout: batas satu perintah DevTools. Chromium yang baru menyala di
// VPS kecil bisa diam puluhan detik saat membuka halaman pertama.
const cdpCallTimeout = 45 * time.Second

// ErrBrowserDown berarti container browser login tidak berjalan.
var ErrBrowserDown = errors.New("browser login belum berjalan: jalankan service login-browser (docker compose up -d login-browser)")

// Browser mengendalikan Chromium di satu container browser login lewat
// DevTools: membuka jendela login di browser context sekali pakai, lalu
// mengambil cookie situsnya setelah user login lewat layar noVNC.
type Browser struct {
	name     string // nama container (di-resolve lewat DNS Docker)
	fallback bool   // tidak ter-resolve = 127.0.0.1 (middleware lewat go run di laptop)

	mu   sync.Mutex
	ip   string            // hasil resolve terakhir; dikosongkan bila DevTools tidak menjawab
	main map[string]string // browser context -> tab halaman login
	// tab login -> kapan terakhir dimuat ulang karena halaman error, dan berapa kali
	reloaded map[string]reloadState
}

type reloadState struct {
	at    time.Time
	count int
}

// Batas muat ulang otomatis halaman login yang gagal terbuka.
const (
	reloadGap = 5 * time.Second
	reloadMax = 20
)

// NewShared membuat Browser untuk browser login bersama (service
// login-browser). Di Docker, middleware menjangkaunya lewat nama service; saat
// middleware dijalankan di luar Docker, port-nya dibuka di 127.0.0.1.
func NewShared() *Browser { return &Browser{name: sharedHost, fallback: true} }

// host mengembalikan IP container. DevTools hanya menerima Host berupa IP atau
// localhost, jadi nama container di-resolve dulu.
// Hasilnya disimpan: di VPS yang sibuk DNS Docker bisa lambat, dan nama (bukan
// IP) membuat DevTools menolak permintaan.
func (b *Browser) host(ctx context.Context) string {
	b.mu.Lock()
	ip := b.ip
	b.mu.Unlock()
	if ip != "" {
		return ip
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if ips, err := net.DefaultResolver.LookupIPAddr(ctx, b.name); err == nil && len(ips) > 0 {
		ip = ips[0].IP.String()
		b.mu.Lock()
		b.ip = ip
		b.mu.Unlock()
		return ip
	}
	if b.fallback {
		return "127.0.0.1"
	}
	return b.name
}

// VNCAddr mengembalikan host:port websockify untuk layar login.
func (b *Browser) VNCAddr(ctx context.Context) string {
	return net.JoinHostPort(b.host(ctx), strconv.Itoa(vncPort))
}

// Available melaporkan apakah browser login bisa dihubungi.
func (b *Browser) Available(ctx context.Context) bool {
	_, err := b.debuggerURL(ctx)
	return err == nil
}

func (b *Browser) debuggerURL(ctx context.Context) (string, error) {
	addr := net.JoinHostPort(b.host(ctx), strconv.Itoa(cdpPort))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/json/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.forgetIP() // container mungkin dibuat ulang dengan IP lain
		return "", ErrBrowserDown
	}
	defer resp.Body.Close()
	var v struct {
		URL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&v); err != nil || v.URL == "" {
		b.forgetIP()
		return "", ErrBrowserDown
	}
	// URL-nya berisi alamat internal container (localhost:9222): arahkan ke socat
	u, err := url.Parse(v.URL)
	if err != nil {
		return "", err
	}
	u.Host = addr
	return u.String(), nil
}

func (b *Browser) forgetIP() {
	b.mu.Lock()
	b.ip = ""
	b.mu.Unlock()
}

// call menjalankan satu perintah DevTools di level browser.
func (b *Browser) call(ctx context.Context, method string, params, out any) error {
	wsURL, err := b.debuggerURL(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cdpCallTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("DevTools tidak dapat dihubungi: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)

	msg, _ := json.Marshal(map[string]any{"id": 1, "method": method, "params": params})
	if err := conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("DevTools %s: %w", method, err)
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &r) != nil || r.ID != 1 {
			continue // event, bukan jawaban
		}
		if r.Error != nil {
			return fmt.Errorf("DevTools %s: %s", method, r.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	}
}

// StartLogin membuka halaman login di browser context baru (seperti jendela
// Incognito) dan menampilkannya di layar. Hasilnya id context.
func (b *Browser) StartLogin(ctx context.Context, loginURL string) (string, error) {
	var bc struct {
		ID string `json:"browserContextId"`
	}
	if err := b.call(ctx, "Target.createBrowserContext", map[string]any{}, &bc); err != nil {
		return "", err
	}
	var t struct {
		ID string `json:"targetId"`
	}
	if err := b.call(ctx, "Target.createTarget", map[string]any{
		"url": loginURL, "browserContextId": bc.ID, "newWindow": true,
	}, &t); err != nil {
		_ = b.Dispose(ctx, bc.ID)
		return "", err
	}
	_ = b.call(ctx, "Target.activateTarget", map[string]any{"targetId": t.ID}, nil)
	b.fullscreen(ctx, t.ID)
	b.mu.Lock()
	if b.main == nil {
		b.main = map[string]string{}
	}
	b.main[bc.ID] = t.ID
	b.mu.Unlock()
	return bc.ID, nil
}

// CloseStrayTabs menutup tab yang dibuka user sendiri di jendela login (Ctrl+T,
// Ctrl+N, klik tengah), supaya layar login hanya berisi halaman login. Popup
// yang dibuka halaman login (verifikasi Google, "Login dengan ...") punya
// pembuka, jadi tetap dibiarkan. Mengembalikan jumlah tab yang ditutup.
func (b *Browser) CloseStrayTabs(ctx context.Context, contextID string) (int, error) {
	b.mu.Lock()
	main := b.main[contextID]
	b.mu.Unlock()
	if main == "" {
		return 0, nil
	}
	var r struct {
		Infos []struct {
			ID       string `json:"targetId"`
			Type     string `json:"type"`
			Opener   string `json:"openerId"`
			Context  string `json:"browserContextId"`
			Attached bool   `json:"attached"`
		} `json:"targetInfos"`
	}
	if err := b.call(ctx, "Target.getTargets", map[string]any{}, &r); err != nil {
		return 0, err
	}
	closed := 0
	for _, t := range r.Infos {
		if t.Type != "page" || t.Context != contextID || t.ID == main || t.Opener != "" {
			continue
		}
		if err := b.call(ctx, "Target.closeTarget", map[string]any{"targetId": t.ID}, nil); err == nil {
			closed++
		}
	}
	if closed > 0 {
		_ = b.call(ctx, "Target.activateTarget", map[string]any{"targetId": main}, nil)
	}
	// layar penuh lagi bila user keluar dengan F11/Esc
	b.fullscreen(ctx, main)
	b.reloadIfError(ctx, main)
	return closed, nil
}

// reloadIfError memuat ulang tab login bila yang tampil halaman error Chrome
// ("This site can't be reached"), misalnya karena koneksi putus sesaat saat
// VPS sibuk menyalakan Chromium. Bilah alamat disembunyikan, jadi user tidak
// bisa memuat ulang sendiri. Paling sering sekali per reloadGap, paling banyak
// reloadMax kali per tab.
func (b *Browser) reloadIfError(ctx context.Context, targetID string) {
	b.mu.Lock()
	st := b.reloaded[targetID]
	b.mu.Unlock()
	if st.count >= reloadMax || time.Since(st.at) < reloadGap {
		return
	}
	var ev struct {
		Result struct {
			Value bool `json:"value"`
		} `json:"result"`
	}
	if err := b.callTarget(ctx, targetID, "Runtime.evaluate", map[string]any{
		"expression": `location.protocol === "chrome-error:"`, "returnByValue": true,
	}, &ev); err != nil || !ev.Result.Value {
		return
	}
	b.mu.Lock()
	if b.reloaded == nil {
		b.reloaded = map[string]reloadState{}
	}
	b.reloaded[targetID] = reloadState{at: time.Now(), count: st.count + 1}
	b.mu.Unlock()
	_ = b.callTarget(ctx, targetID, "Page.reload", map[string]any{"ignoreCache": true}, nil)
}

// callTarget menjalankan satu perintah DevTools di dalam satu tab: menempel
// ke tab itu (sesi flatten) lalu mengirim perintahnya di sesi tersebut.
func (b *Browser) callTarget(ctx context.Context, targetID, method string, params, out any) error {
	wsURL, err := b.debuggerURL(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cdpCallTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("DevTools tidak dapat dihubungi: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)

	type reply struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	send := func(msg map[string]any) (json.RawMessage, error) {
		data, _ := json.Marshal(msg)
		if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
			return nil, err
		}
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return nil, fmt.Errorf("DevTools %v: %w", msg["method"], err)
			}
			var r reply
			if json.Unmarshal(data, &r) != nil || r.ID != msg["id"] {
				continue // event, bukan jawaban
			}
			if r.Error != nil {
				return nil, fmt.Errorf("DevTools %v: %s", msg["method"], r.Error.Message)
			}
			return r.Result, nil
		}
	}
	res, err := send(map[string]any{"id": 1, "method": "Target.attachToTarget",
		"params": map[string]any{"targetId": targetID, "flatten": true}})
	if err != nil {
		return err
	}
	var at struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res, &at); err != nil || at.SessionID == "" {
		return fmt.Errorf("DevTools: tidak bisa menempel ke tab %s", targetID)
	}
	res, err = send(map[string]any{"id": 2, "sessionId": at.SessionID, "method": method, "params": params})
	if err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(res, out)
	}
	return nil
}

// fullscreen membuat jendela tab ini layar penuh: bilah tab, bilah alamat, dan
// menu tidak tampil, jadi user tidak bisa membuka tab baru atau mengetik
// alamat lain. Gagal diabaikan (layar tetap bisa dipakai, hanya dengan bilah).
func (b *Browser) fullscreen(ctx context.Context, targetID string) {
	var w struct {
		ID     int `json:"windowId"`
		Bounds struct {
			State string `json:"windowState"`
		} `json:"bounds"`
	}
	if err := b.call(ctx, "Browser.getWindowForTarget", map[string]any{"targetId": targetID}, &w); err != nil || w.ID == 0 {
		return
	}
	if w.Bounds.State == "fullscreen" {
		return
	}
	_ = b.call(ctx, "Browser.setWindowBounds", map[string]any{
		"windowId": w.ID, "bounds": map[string]any{"windowState": "fullscreen"},
	}, nil)
}

// Cookies mengambil cookie dari browser context login, hanya untuk domain
// yang disebut (dan subdomainnya). Bila nama yang sama ada di beberapa
// domain, cookie di domain yang persis disebut menang atas subdomain.
func (b *Browser) Cookies(ctx context.Context, contextID string, domains []string) (map[string]string, error) {
	var r struct {
		Cookies []struct {
			Name   string `json:"name"`
			Value  string `json:"value"`
			Domain string `json:"domain"`
		} `json:"cookies"`
	}
	if err := b.call(ctx, "Storage.getCookies", map[string]any{"browserContextId": contextID}, &r); err != nil {
		return nil, err
	}
	out := map[string]string{}
	exact := map[string]bool{}
	for _, c := range r.Cookies {
		d := strings.TrimPrefix(c.Domain, ".")
		top, ok := matchDomain(d, domains)
		if c.Value == "" || !ok {
			continue
		}
		if _, seen := out[c.Name]; !seen || (top && !exact[c.Name]) {
			out[c.Name], exact[c.Name] = c.Value, top
		}
	}
	return out, nil
}

// matchDomain melaporkan apakah host termasuk salah satu domain, dan apakah
// persis domain itu (bukan subdomain).
func matchDomain(host string, domains []string) (exact, ok bool) {
	for _, d := range domains {
		if host == d {
			return true, true
		}
		if strings.HasSuffix(host, "."+d) {
			ok = true
		}
	}
	return false, ok
}

// Dispose menutup browser context login: browser melupakan sesinya, supaya
// sesi itu hanya dipakai (dan diperbarui) oleh middleware.
func (b *Browser) Dispose(ctx context.Context, contextID string) error {
	b.mu.Lock()
	delete(b.reloaded, b.main[contextID])
	delete(b.main, contextID)
	b.mu.Unlock()
	return b.call(ctx, "Target.disposeBrowserContext", map[string]any{"browserContextId": contextID}, nil)
}
