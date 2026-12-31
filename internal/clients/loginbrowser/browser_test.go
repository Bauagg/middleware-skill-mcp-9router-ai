package loginbrowser

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// fakeCDP meniru DevTools Chromium secukupnya untuk tes tab.
type fakeCDP struct {
	mu         sync.Mutex
	closed     []string
	fullscreen int
	errorPage  bool // tab login sedang menampilkan halaman error Chrome
	reloads    int
}

func (f *fakeCDP) serve(t *testing.T) func() {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cdpPort))
	if err != nil {
		t.Skip("port DevTools tes dipakai:", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"webSocketDebuggerUrl":"ws://localhost:9222/devtools/browser/x"}`)
	})
	mux.HandleFunc("/devtools/browser/x", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var req struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.Unmarshal(data, &req)
			var result any = map[string]any{}
			switch req.Method {
			case "Target.getTargets":
				result = map[string]any{"targetInfos": []map[string]any{
					{"targetId": "main", "type": "page", "browserContextId": "ctx"},
					{"targetId": "ctrlT", "type": "page", "browserContextId": "ctx"},
					{"targetId": "popup", "type": "page", "browserContextId": "ctx", "openerId": "main"},
					{"targetId": "other", "type": "page", "browserContextId": "ctx2"},
					{"targetId": "sw", "type": "service_worker", "browserContextId": "ctx"},
				}}
			case "Browser.getWindowForTarget":
				result = map[string]any{"windowId": 7, "bounds": map[string]any{"windowState": "normal"}}
			case "Browser.setWindowBounds":
				f.mu.Lock()
				f.fullscreen++
				f.mu.Unlock()
			case "Target.closeTarget":
				f.mu.Lock()
				f.closed = append(f.closed, req.Params["targetId"].(string))
				f.mu.Unlock()
			case "Target.attachToTarget":
				result = map[string]any{"sessionId": "s-" + req.Params["targetId"].(string)}
			case "Runtime.evaluate":
				f.mu.Lock()
				result = map[string]any{"result": map[string]any{"type": "boolean", "value": f.errorPage}}
				f.mu.Unlock()
			case "Page.reload":
				f.mu.Lock()
				f.reloads++
				f.errorPage = false
				f.mu.Unlock()
			}
			out, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			_ = c.Write(r.Context(), websocket.MessageText, out)
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	return func() { srv.Close() }
}

func TestCloseStrayTabs(t *testing.T) {
	f := &fakeCDP{}
	defer f.serve(t)()
	b := &Browser{name: "127.0.0.1", main: map[string]string{"ctx": "main"}}
	n, err := b.CloseStrayTabs(context.Background(), "ctx")
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if n != 1 || len(f.closed) != 1 || f.closed[0] != "ctrlT" {
		t.Fatalf("ditutup %v (n=%d); mau hanya tab Ctrl+T", f.closed, n)
	}
	if f.fullscreen != 1 {
		t.Fatalf("jendela login tidak dibuat layar penuh lagi (%d)", f.fullscreen)
	}
}

func TestReloadErrorPage(t *testing.T) {
	f := &fakeCDP{}
	defer f.serve(t)()
	b := &Browser{name: "127.0.0.1", main: map[string]string{"ctx": "main"}}
	ctx := context.Background()

	// halaman normal: tidak dimuat ulang
	if _, err := b.CloseStrayTabs(ctx, "ctx"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.reloads != 0 {
		t.Fatalf("halaman normal dimuat ulang %d kali", f.reloads)
	}
	f.errorPage = true
	f.mu.Unlock()

	// halaman error: dimuat ulang sekali
	if _, err := b.CloseStrayTabs(ctx, "ctx"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.reloads != 1 {
		t.Fatalf("halaman error dimuat ulang %d kali; mau 1", f.reloads)
	}
	// error lagi, tapi belum lewat jeda: belum dimuat ulang lagi
	f.errorPage = true
	f.mu.Unlock()
	if _, err := b.CloseStrayTabs(ctx, "ctx"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reloads != 1 {
		t.Fatalf("dimuat ulang lagi sebelum jeda %v (%d kali)", reloadGap, f.reloads)
	}
}
