package proxy

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// "Hallo" adalah basa-basi, jadi Prepare tidak butuh Cache dan Selector.
func TestAccountSource(t *testing.T) {
	const (
		text  = `{"model":"m","messages":[{"role":"user","content":"Hallo"}]}`
		image = `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]},{"role":"user","content":"Hallo"}]}`
	)
	cases := []struct {
		name       string
		source     string
		body       string
		fb         fakeFallback
		status     int
		contains   string
		router     int // panggilan ke 9Router
		account    int // panggilan ke akun AI
		fromHeader string
	}{
		{"tanpa header tetap 9Router dulu", "", text, fakeFallback{can: true}, 200, "jawaban 9router", 1, 0, ""},
		{"akun dulu", SourceAccountFirst, text, fakeFallback{can: true}, 200, "jawaban cadangan", 0, 1, SourceAccount},
		{"akun dulu, belum ada akun", SourceAccountFirst, text, fakeFallback{}, 200, "jawaban 9router", 1, 0, ""},
		{"akun dulu, akunnya gagal", SourceAccountFirst, text, fakeFallback{can: true, err: errors.New("gagal")}, 200, "jawaban 9router", 1, 1, ""},
		{"akun dulu, ada gambar", SourceAccountFirst, image, fakeFallback{can: true}, 200, "jawaban 9router", 1, 0, ""},
		{"hanya akun", SourceAccountOnly, text, fakeFallback{can: true}, 200, "jawaban cadangan", 0, 1, SourceAccount},
		{"hanya akun, belum ada akun", SourceAccountOnly, text, fakeFallback{}, 402, errTypeNoAccount, 0, 0, ""},
		{"hanya akun, limitnya habis", SourceAccountOnly, text, fakeFallback{cooling: true}, 429, errTypeAccountLimit, 0, 0, ""},
		{"hanya akun, akunnya gagal", SourceAccountOnly, text, fakeFallback{can: true, err: errors.New("gagal")}, 502, errTypeAccountError, 0, 1, ""},
	}
	gin.SetMode(gin.TestMode)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routerCalls := 0
			router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				routerCalls++
				if r.Header.Get(SourceHeader) != "" {
					t.Error("header pilihan sumber tidak boleh sampai ke 9Router")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"jawaban 9router"}}]}`)
			}))
			defer router.Close()

			fb := tc.fb
			h := NewController(NewService(Deps{Upstream: clients.NewNineRouter(true), Fallback: &fb}), nil, nil)
			engine := gin.New()
			RegisterRoutes(engine, h)
			// server sungguhan: ReverseProxy butuh ResponseWriter dengan CloseNotifier
			server := httptest.NewServer(engine)
			defer server.Close()
			req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(userctx.RouterKeyHeader, "k")
			req.Header.Set("X-Router-URL", router.URL)
			req.Header.Set("X-User-Id", "u1")
			req.Header.Set(SourceHeader, tc.source)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)

			if res.StatusCode != tc.status || !strings.Contains(string(body), tc.contains) {
				t.Fatalf("dapat %d %s, seharusnya %d berisi %q", res.StatusCode, body, tc.status, tc.contains)
			}
			if routerCalls != tc.router || fb.calls != tc.account {
				t.Fatalf("9Router %d kali dan akun %d kali, seharusnya %d dan %d", routerCalls, fb.calls, tc.router, tc.account)
			}
			if got := res.Header.Get(SourceHeader); got != tc.fromHeader {
				t.Fatalf("%s = %q, seharusnya %q", SourceHeader, got, tc.fromHeader)
			}
		})
	}
}
