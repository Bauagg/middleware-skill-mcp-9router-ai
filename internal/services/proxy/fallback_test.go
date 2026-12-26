package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

type fakeFallback struct {
	can     bool
	cooling bool
	err     error
	calls   int
}

func (f *fakeFallback) CanChat(context.Context) bool    { return f.can }
func (f *fakeFallback) HasAccount(context.Context) bool { return f.can || f.cooling }

func (f *fakeFallback) Chat(context.Context, []clients.ChatMessage) (string, string, error) {
	f.calls++
	if f.err != nil {
		return "", "", f.err
	}
	return "jawaban cadangan", "Gemini (akun tes)", nil
}

const (
	bodyModelUnavailable = `{"error":{"message":"[400]: {\"error\":{\"type\":\"server_error\",\"message\":\"Upstream request failed: Model is unavailable.\"}}"}}`
	bodyBadRequest       = `{"error":{"message":"This model's maximum context length is 128000 tokens","type":"invalid_request_error"}}`
)

func TestFallback(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		can      bool
		fallback bool
	}{
		{"model tidak tersedia (400)", 400, bodyModelUnavailable, true, true},
		{"limit dijawab 400", 400, `{"error":{"message":"You exceeded your current quota"}}`, true, true},
		{"limit 429", 429, `{"error":{"message":"Too many requests"}}`, true, true},
		{"error server 503", 503, `{}`, true, true},
		{"request salah (400)", 400, bodyBadRequest, true, false},
		{"tanpa akun AI", 400, bodyModelUnavailable, false, false},
	}
	run := map[string]func(*Service, http.ResponseWriter, *http.Request, *Prepared) clients.Result{
		"tanpa tool":  (*Service).ForwardChat,
		"dengan tool": (*Service).RunWithTools,
	}
	for path, call := range run {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer router.Close()

				fb := &fakeFallback{can: tc.can}
				s := NewService(Deps{Upstream: clients.NewNineRouter(true), Fallback: fb, ToolMaxSteps: 2})
				p := &Prepared{Model: "m", Body: []byte(`{"model":"m","messages":[{"role":"user","content":"Hallo"}]}`)}
				ctx := userctx.WithRouterKey(userctx.WithRouterURL(context.Background(), router.URL), "k")
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(p.Body))).WithContext(ctx)
				rec := httptest.NewRecorder()

				call(s, rec, req, p)

				if got := fb.calls == 1; got != tc.fallback {
					t.Fatalf("cadangan dipakai = %v, seharusnya %v (respons %d %s)", got, tc.fallback, rec.Code, rec.Body)
				}
				if !tc.fallback {
					if rec.Code != tc.status || rec.Body.String() != tc.body {
						t.Fatalf("error asli harus diteruskan utuh, dapat %d %s", rec.Code, rec.Body)
					}
					return
				}
				var out struct {
					Choices []struct {
						Message struct{ Content string } `json:"message"`
					} `json:"choices"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Choices) != 1 || out.Choices[0].Message.Content != "jawaban cadangan" {
					t.Fatalf("jawaban cadangan tidak sampai: %d %s", rec.Code, rec.Body)
				}
			})
		}
	}
}

func TestChatMessagesMarksImages(t *testing.T) {
	got := chatMessages([]json.RawMessage{
		json.RawMessage(`{"role":"user","content":[{"type":"text","text":"Total nota ini?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]}`),
		json.RawMessage(`{"role":"user","content":"Hallo"}`),
	})
	if len(got) != 2 || !strings.HasPrefix(got[0].Content, "Total nota ini?") || !strings.Contains(got[0].Content, "melampirkan gambar") || got[1].Content != "Hallo" {
		t.Fatalf("pesan untuk cadangan keliru: %+v", got)
	}
}
