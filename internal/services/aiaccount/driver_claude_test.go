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

func TestClaudeSession(t *testing.T) {
	var sent map[string]any
	reply := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"","signature":"x"},{"type":"text","text":"Omzet Rp10.000"}],"usage":{"input_tokens":1,"output_tokens":1}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, kind string) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"`+kind+`","message":"gagal"}}`)
		}
		switch strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") {
		case "sk-ant-salah":
			fail(http.StatusUnauthorized, "authentication_error")
		case "sk-ant-habis":
			fail(http.StatusPaymentRequired, "billing_error")
		case "sk-ant-gangguan":
			w.Header().Set("X-Should-Retry", "false")
			fail(529, "overloaded_error")
		default:
			if r.URL.Path == "/v1/models" {
				_, _ = io.WriteString(w, `{"data":[],"has_more":false}`)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&sent)
			_, _ = io.WriteString(w, reply)
		}
	}))
	defer srv.Close()

	open := func(key string) Session {
		return claudeDriver{}.Open(&Provider{BaseURL: srv.URL, ChatModel: "claude-opus-5-6"}, map[string]string{secretAPIKey: key})
	}
	ctx := context.Background()
	talk := []clients.ChatMessage{
		{Role: "system", Content: "Kamu asisten"}, {Role: "user", Content: "Halo"},
		{Role: "assistant", Content: "Hai"}, {Role: "user", Content: ""}, {Role: "user", Content: "Omzet?"},
	}

	if err := open("sk-ant-benar").Check(ctx); err != nil {
		t.Fatalf("key benar ditolak: %v", err)
	}
	got, err := open("sk-ant-benar").Chat(ctx, talk)
	if err != nil || got != "Omzet Rp10.000" {
		t.Fatalf("jawaban %q, %v", got, err)
	}
	var roles []string
	for _, m := range sent["messages"].([]any) {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,user" || len(sent["system"].([]any)) != 1 || sent["fallbacks"] != "default" {
		t.Errorf("permintaan salah: %v", sent)
	}
	if _, err := open("sk-ant-benar").Image(ctx, "kopi", ""); !errors.Is(err, ErrUnsupported) {
		t.Errorf("gambar = %v, want ErrUnsupported", err)
	}

	for key, want := range map[string]error{"sk-ant-salah": ErrAuth, "sk-ant-habis": ErrUsageLimit, "sk-ant-gangguan": ErrTemporary} {
		if _, err := open(key).Chat(ctx, talk); !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", key, err, want)
		}
	}
}
