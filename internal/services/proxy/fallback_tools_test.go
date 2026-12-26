package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/llmtool"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// scriptedFallback membalas berurutan; balasan terakhir diulang.
type scriptedFallback struct {
	replies []string
	seen    [][]clients.ChatMessage
}

func (f *scriptedFallback) CanChat(context.Context) bool    { return true }
func (f *scriptedFallback) HasAccount(context.Context) bool { return true }

func (f *scriptedFallback) Chat(_ context.Context, m []clients.ChatMessage) (string, string, error) {
	f.seen = append(f.seen, m)
	return f.replies[min(len(f.seen), len(f.replies))-1], "Gemini (akun tes)", nil
}

type recordingTools struct{ calls []string }

func (t *recordingTools) Select(context.Context, string) []llmtool.Spec { return nil }
func (t *recordingTools) Has(context.Context, string) bool              { return true }
func (t *recordingTools) Call(_ context.Context, name, args string) llmtool.Result {
	t.calls = append(t.calls, name+" "+args)
	return llmtool.Result{Text: `{"karyawans.count":"7"}`}
}

func TestFallbackRunsTools(t *testing.T) {
	const ask = "```json\n{\"tool\": \"luma__data_query\", \"arguments\": {\"measures\": [\"karyawans.count\"]}}\n```"
	cases := []struct {
		name    string
		replies []string
		status  int
		calls   int
		body    string
	}{
		{"memakai tool lalu menjawab", []string{ask, "Karyawanmu 7 orang."}, 200, 1, "Karyawanmu 7 orang."},
		{"langsung menjawab", []string{"Halo juga."}, 200, 0, "Halo juga."},
		{"tool yang tidak ditawarkan tidak dijalankan", []string{`{"tool": "hapus_semua", "arguments": {}}`}, 200, 0, "hapus_semua"},
		{"menolak sekali lalu menjawab", []string{ask, "Saya adalah model bahasa, dan saya tidak dirancang untuk itu.", "Karyawanmu 7 orang."}, 200, 1, "Karyawanmu 7 orang."},
		{"dua tool dalam satu balasan", []string{ask + "\n" + `{"tool": "luma__data_query", "arguments": {"limit": 5}}`, "Karyawanmu 7 orang."}, 200, 2, "Karyawanmu 7 orang."},
		{"menyerah lalu melanjutkan", []string{"Datanya belum sempat ditarik, silakan kirim ulang pertanyaannya.", ask, "Karyawanmu 7 orang."}, 200, 1, "Karyawanmu 7 orang."},
		{"menyerah terus", []string{"Saya tidak punya akses ke data itu."}, 200, 0, "tidak punya akses"},
		{"menolak terus", []string{ask, "Saya tidak diprogram untuk melakukan hal itu."}, 503, 1, "menolak menjawab"},
		{"menolak dua kali padahal datanya ada", []string{ask, "Saya tidak diprogram untuk itu.", "Saya tidak diprogram untuk itu.", "Karyawanmu 7 orang."}, 200, 1, "Karyawanmu 7 orang."},
		{"meminta tool terus", []string{ask}, 503, 2, "tanpa menjawab"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{}`)
			}))
			defer router.Close()

			fb, tools := &scriptedFallback{replies: tc.replies}, &recordingTools{}
			s := NewService(Deps{Upstream: clients.NewNineRouter(true), Fallback: fb, Tools: tools, ToolMaxSteps: 2})
			p := &Prepared{Model: "m", Query: "karyawanku berapa", ToolNames: []string{"luma__data_query"}, Body: []byte(`{"model":"m",
				"messages":[{"role":"user","content":"karyawanku berapa"}],
				"tools":[{"type":"function","function":{"name":"luma__data_query","description":"Data usaha","parameters":{"type":"object"}}}]}`)}
			ctx := userctx.WithRouterKey(userctx.WithRouterURL(context.Background(), router.URL), "k")
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
			rec := httptest.NewRecorder()

			s.RunWithTools(rec, req, p)

			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("respons %d %s", rec.Code, rec.Body)
			}
			if len(tools.calls) != tc.calls || len(p.ToolCalls) != tc.calls {
				t.Fatalf("tool dipanggil %v, tercatat %v", tools.calls, p.ToolCalls)
			}
			if first := fb.seen[0][0]; first.Role != "system" || !strings.Contains(first.Content, "luma__data_query: Data usaha") {
				t.Fatalf("daftar tool tidak sampai ke cadangan: %+v", first)
			}
			if tc.calls == 1 {
				if tools.calls[0] != `luma__data_query {"measures": ["karyawans.count"]}` {
					t.Fatalf("argumen berubah: %s", tools.calls[0])
				}
				if last := lastMessage(fb.seen); last.Role != "user" || !strings.Contains(last.Content, `"karyawans.count":"7"`) {
					t.Fatalf("hasil tool tidak sampai ke cadangan: %+v", last)
				} else if !strings.Contains(last.Content, "karyawanku berapa\n"+fallbackNextStep) {
					t.Fatalf("pertanyaan user tidak diulang setelah hasil tool: %+v", last)
				}
			}
		})
	}
}

func TestGaveUp(t *testing.T) {
	cases := map[string]bool{
		"Saat ini saya belum bisa mengambil data refund karena batas pemanggilan data untuk permintaan ini sudah habis.": true,
		"Silakan coba tanyakan lagi dalam pesan baru.":                                                                   true,
		"Batas pencarian data sudah tercapai. Silakan tanyakan kembali.":                                                 true,
		"Maaf, saya tidak punya akses ke tool data Luma.":                                                                true,
		"Omzet Desember Rp6.373.580 dari 110 transaksi lunas.":                                                           false,
		"Ada 4 refund senilai Rp387.400. Cek alasannya supaya tidak terjadi lagi.":                                       false,
		"Stok Mie Telur tinggal 28,6%. Sebaiknya beli lagi minggu ini.":                                                  false,
		"Omzet turun 5%. " + strings.Repeat("Rincian per produk ada di tabel. ", 30) + "Modal belum bisa dihitung.":      false,
	}
	for text, want := range cases {
		if got := gaveUp(text); got != want {
			t.Errorf("gaveUp(%q) = %v", text, got)
		}
	}
}

// Daftar data ikut di pesan pertama, dan kegagalannya tidak menghentikan chat.
func TestFallbackCatalog(t *testing.T) {
	const name = "luma__data_model"
	tools := &recordingTools{}
	s := NewService(Deps{Tools: tools})
	p := &Prepared{ToolNames: []string{"luma__data_query", name}}
	if got := s.fallbackCatalog(context.Background(), p); !strings.Contains(got, `"karyawans.count":"7"`) || len(tools.calls) != 1 || tools.calls[0] != name+" {}" {
		t.Fatalf("daftar data %q, tool dipanggil %v", got, tools.calls)
	}
	if got := s.fallbackCatalog(context.Background(), &Prepared{ToolNames: []string{"luma__data_query"}}); got != "" || len(tools.calls) != 1 {
		t.Fatalf("tanpa data_model seharusnya kosong: %q, %v", got, tools.calls)
	}
	s = NewService(Deps{Tools: &failingTools{}})
	if got := s.fallbackCatalog(context.Background(), &Prepared{ToolNames: []string{name}}); got != "" {
		t.Fatalf("daftar data yang gagal seharusnya kosong: %q", got)
	}
}

type failingTools struct{ recordingTools }

func (*failingTools) Call(context.Context, string, string) llmtool.Result {
	return llmtool.Result{Text: "mati", IsError: true}
}

func lastMessage(seen [][]clients.ChatMessage) clients.ChatMessage {
	for _, messages := range seen {
		if m := messages[len(messages)-1]; strings.HasPrefix(m.Content, toolResultPrefix) {
			return m
		}
	}
	return clients.ChatMessage{}
}

// Jawaban yang menyerah tidak ikut dikirim lagi saat datanya diminta ulang.
func TestFallbackAsksForDataAfterGivingUp(t *testing.T) {
	const gaveUpText = "Maaf, saya belum bisa mengambil data refund."
	fb := &scriptedFallback{replies: []string{gaveUpText, `{"tool": "luma__data_query", "arguments": {}}`, "Ada 4 refund."}}
	s := NewService(Deps{Fallback: fb, Tools: &recordingTools{}, ToolMaxSteps: 3})
	p := &Prepared{Query: "berapa refund", ToolNames: []string{"luma__data_query"}, Body: []byte(`{"tools":[{"function":{"name":"luma__data_query"}}]}`)}
	text, _, err := s.fallbackAnswer(context.Background(), &toolWriter{}, p, []clients.ChatMessage{{Role: "user", Content: "berapa refund"}})
	if err != nil || text != "Ada 4 refund." {
		t.Fatalf("jawaban %q, error %v", text, err)
	}
	second := fb.seen[1]
	if len(second) != 2 || second[0].Role != "system" || second[1].Content != askForDataPrompt("berapa refund") {
		t.Fatalf("percakapan kedua: %+v", second)
	}
}

func TestIsRefusal(t *testing.T) {
	for text, want := range map[string]bool{
		"Saya hanya model bahasa dan tidak bisa membantu Anda untuk itu.":                                                   true,
		"Ya, saya model bahasa buatan Google.":                                                                              false,
		"Saya tidak bisa membantu Anda karena saya hanya model bahasa dan tidak mampu memahami dan merespons hal tersebut.": true,
		"Saya adalah model bahasa buatan Google.":                                                                           false,
		"Omzet minggu ini Rp948.480.":                                                                                       false,
		"Kasir ini tidak dirancang untuk grosir. " + strings.Repeat("Penjelasan panjang. ", 20):                             false,
	} {
		if got := isRefusal(text); got != want {
			t.Errorf("isRefusal(%q) = %v", text, got)
		}
	}
}
