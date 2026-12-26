package aiaccount

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
)

const goodKey = "sk-benar"

// PNG 1x1
const pngBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// fakeOpenAI meniru API OpenAI: 401-nya mengulang sebagian key, seperti aslinya.
func fakeOpenAI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case key == "sk-habis" && r.URL.Path != "/models":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"You exceeded your current quota"}}`)
			return
		case key != goodKey && key != "sk-habis":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": "Incorrect API key provided: " + key}})
			return
		}
		switch r.URL.Path {
		case "/models":
			_, _ = io.WriteString(w, `{"data":[]}`)
		case "/chat/completions":
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"Halo"}}]}`)
		case "/images/generations":
			_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+pngBase64+`"}]}`)
		case "/images/edits":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("form tidak terbaca: %v", err)
			}
			files := r.MultipartForm.File["image[]"]
			if len(files) != 1 || files[0].Header.Get("Content-Type") != "image/png" || r.FormValue("model") != "gambar" {
				t.Errorf("form salah: %+v", r.MultipartForm)
			}
			_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+pngBase64+`"}]}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func openTestSession(srv *httptest.Server, key string) *openaiSession {
	d := chatgptAPIDriver{openaiDriver{images: clients.NewImageClient(true), http: srv.Client()}}
	p := &Provider{BaseURL: srv.URL, ChatModel: "teks", ImageModel: "gambar"}
	return d.Open(p, map[string]string{secretAPIKey: key}).(*openaiSession)
}

func TestOpenAISession(t *testing.T) {
	srv := fakeOpenAI(t)
	ctx := context.Background()
	input := []clients.InputImage{{Data: []byte("foto"), MIME: "image/png"}}
	calls := map[string]func(*openaiSession) error{
		"chat": func(s *openaiSession) error {
			_, err := s.Chat(ctx, []clients.ChatMessage{{Role: "user", Content: "Halo"}})
			return err
		},
		"gambar":           func(s *openaiSession) error { _, err := s.Image(ctx, "kopi", "1024x1024"); return err },
		"gambar dari foto": func(s *openaiSession) error { _, err := s.ImageWith(ctx, "kopi", "1024x1024", input); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			if err := call(openTestSession(srv, goodKey)); err != nil {
				t.Fatalf("key benar gagal: %v", err)
			}
			if err := call(openTestSession(srv, "sk-habis")); !errors.Is(err, ErrUsageLimit) {
				t.Fatalf("kuota habis = %v, want ErrUsageLimit", err)
			}
			err := call(openTestSession(srv, "sk-salah"))
			if !errors.Is(err, ErrAuth) {
				t.Fatalf("key salah = %v, want ErrAuth", err)
			}
			if strings.Contains(err.Error(), "sk-salah") {
				t.Fatalf("pesan error memuat key: %v", err)
			}
		})
	}
}

func TestVerifyKey(t *testing.T) {
	srv := fakeOpenAI(t)
	d := chatgptAPIDriver{openaiDriver{http: srv.Client()}}
	verify := func(baseURL, key string) error {
		p := &Provider{Name: "ChatGPT", BaseURL: baseURL, Info: d.Info()}
		return verifyKey(context.Background(), p, d, map[string]string{secretAPIKey: key})
	}
	if err := verify(srv.URL, goodKey); err != nil {
		t.Fatalf("key benar ditolak: %v", err)
	}
	if err := verify(srv.URL, "sk-salah"); err == nil || strings.Contains(err.Error(), "sk-salah") {
		t.Fatalf("key salah = %v", err)
	}
	if err := verify("http://127.0.0.1:1", goodKey); err != nil {
		t.Fatalf("gangguan jaringan tidak boleh menahan penyimpanan: %v", err)
	}
}
