package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/llmtool"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

type slowTools struct{ recordingTools }

func (t *slowTools) Call(ctx context.Context, name, args string) llmtool.Result {
	time.Sleep(30 * time.Millisecond)
	return t.recordingTools.Call(ctx, name, args)
}

// Model yang terus meminta tool tetap dipaksa menjawab: saat putaran habis,
// atau lebih awal saat waktunya habis.
func TestRunWithToolsStops(t *testing.T) {
	for name, tc := range map[string]struct {
		steps int
		limit time.Duration
		calls int
	}{
		"putaran habis": {steps: 3, calls: 3},
		"waktu habis":   {steps: 50, limit: 10 * time.Millisecond, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var lastBody string
			router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var body struct {
					ToolChoice string `json:"tool_choice"`
				}
				_ = json.Unmarshal(raw, &body)
				w.Header().Set("Content-Type", "application/json")
				if body.ToolChoice == "none" {
					lastBody = string(raw)
					_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Ini evaluasinya."},"finish_reason":"stop"}]}`)
					return
				}
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"1","type":"function",
					"function":{"name":"luma__data_query","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
			}))
			defer router.Close()

			tools := &slowTools{}
			s := NewService(Deps{Upstream: clients.NewNineRouter(true), Tools: tools, ToolMaxSteps: tc.steps, ToolMaxTime: tc.limit})
			p := &Prepared{Model: "m", ToolNames: []string{"luma__data_query"},
				Body: []byte(`{"model":"m","messages":[{"role":"user","content":"evaluasi bisnisku"}]}`)}
			ctx := userctx.WithRouterKey(userctx.WithRouterURL(context.Background(), router.URL), "k")
			rec := httptest.NewRecorder()
			s.RunWithTools(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx), p)

			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Ini evaluasinya.") {
				t.Fatalf("respons %d %s", rec.Code, rec.Body)
			}
			if len(tools.calls) != tc.calls {
				t.Errorf("%d tool dipanggil, seharusnya %d", len(tools.calls), tc.calls)
			}
			if !strings.Contains(lastBody, "belum sempat dicek") {
				t.Errorf("putaran terakhir tanpa catatan: %s", lastBody)
			}
		})
	}
}

type bigTools struct{ recordingTools }

func (t *bigTools) Call(ctx context.Context, name, args string) llmtool.Result {
	t.recordingTools.Call(ctx, name, args)
	return llmtool.Result{Text: strings.Repeat("x", 4000)} // sekitar 1.000 token
}

// Hasil semua tool dibatasi bersama: yang melewati batas dipotong, lalu model wajib menjawab.
func TestRunWithToolsTokenBudget(t *testing.T) {
	var final struct {
		Messages []struct{ Role, Content string } `json:"messages"`
	}
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), `"tool_choice":"none"`) {
			_ = json.Unmarshal(raw, &final)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Selesai."},"finish_reason":"stop"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"1","type":"function",
			"function":{"name":"luma__data_query","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
	}))
	defer router.Close()

	tools := &bigTools{}
	s := NewService(Deps{Upstream: clients.NewNineRouter(true), Tools: tools, ToolMaxSteps: 50, ToolMaxTokens: 2500})
	p := &Prepared{Model: "m", ToolNames: []string{"luma__data_query"},
		Body: []byte(`{"model":"m","messages":[{"role":"user","content":"evaluasi bisnisku"}]}`)}
	ctx := userctx.WithRouterKey(userctx.WithRouterURL(context.Background(), router.URL), "k")
	rec := httptest.NewRecorder()
	s.RunWithTools(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx), p)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Selesai.") || len(tools.calls) != 3 {
		t.Fatalf("respons %d %s, %d tool", rec.Code, rec.Body, len(tools.calls))
	}
	var sizes []int
	for _, m := range final.Messages {
		if m.Role == "tool" {
			sizes = append(sizes, strings.Count(m.Content, "x"))
		}
	}
	if len(sizes) != 3 || sizes[0] != 4000 || sizes[1] != 4000 || sizes[2] != 2000 {
		t.Errorf("ukuran hasil %v, seharusnya [4000 4000 2000]", sizes)
	}
}
