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
		}
		out, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
		_ = c.Write(r.Context(), websocket.MessageText, out)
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
