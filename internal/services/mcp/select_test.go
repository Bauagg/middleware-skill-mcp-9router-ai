package mcp

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// Hanya satu server yang tersambung: kata kuncinya ada di semua tool, jadi
// skor BM25-nya hampir nol dan tidak boleh menjadi satu-satunya ukuran.
func TestPickByKeyword(t *testing.T) {
	names := []string{"data_model", "data_query", "list_services", "read_service_doc", "search_service_docs"}
	luma := &conn{name: "luma", cfg: ServerConfig{Keywords: []string{"karyawan", "berapa", "stok", "akun sosial"}}}
	for _, n := range names {
		luma.tools = append(luma.tools, clients.MCPTool{Name: n, Description: "Business data and documents"})
	}
	s := &Service{opt: Options{MaxTools: 4, MinScore: 1}}

	for query, want := range map[string]int{
		"Aku punay karyawan berapa yaaa": 4, // dibatasi MaxTools
		"daftar karyawanku":              4,
		"karywan aktif siapa saja":       4,
		"akun sosial yang tersambung":    4,
		"buatkan puisi tentang hujan":    0,
	} {
		if got := s.pick(context.Background(), []*conn{luma}, query); len(got) != want {
			t.Errorf("%q membawa %d tool, seharusnya %d", query, len(got), want)
		}
	}

	// tool pokok selalu ikut dan paling depan, walau tool lain lebih mirip pesan
	luma.cfg.CoreTools = []string{"data_query", "data_model"}
	luma.tools = append(luma.tools, clients.MCPTool{Name: "karyawan_docs", Description: "karyawan karyawan stok"})
	s.opt.MaxTools = 2
	for _, spec := range s.pick(context.Background(), []*conn{luma}, "evaluasi stok dan karyawan") {
		if spec.Name != "luma__data_query" && spec.Name != "luma__data_model" {
			t.Errorf("tool pokok tergeser oleh %s", spec.Name)
		}
	}
	if got := s.pick(context.Background(), []*conn{luma}, "buatkan puisi tentang hujan"); len(got) != 0 {
		t.Errorf("tool pokok ikut di pesan yang tidak cocok: %s", got[0].Name)
	}
	luma.cfg.CoreTools, s.opt.MaxTools = nil, 4

	// server yang butuh konteks aplikasi pemanggil tidak ditawarkan tanpa konteks itu
	luma.cfg.ForwardHeaders = []string{"X-Luma-Context"}
	if got := s.pick(context.Background(), []*conn{luma}, "karyawan berapa"); len(got) != 0 {
		t.Errorf("tanpa X-Luma-Context tetap menawarkan %s", got[0].Name)
	}

	// tool server lain yang tidak disebut tidak ikut
	// dengan konteks itu, tool pokoknya selalu ikut walau pesannya tidak menyebut data apa pun
	withLuma := userctx.WithRequestHeader(context.Background(), http.Header{"X-Luma-Context": {"token"}})
	luma.cfg.CoreTools = []string{"data_query", "data_model"}
	if got := s.pick(withLuma, []*conn{luma}, "ya lanjut"); len(got) != 2 {
		t.Errorf("pesan lanjutan dari Luma membawa %d tool, seharusnya 2 tool pokok", len(got))
	}
	luma.cfg.CoreTools = nil
	luma.cfg.ForwardHeaders = nil
	canva := &conn{name: "canva", cfg: ServerConfig{Keywords: []string{"desain"}}, tools: []clients.MCPTool{{Name: "create_design"}}}
	for _, spec := range s.pick(context.Background(), []*conn{canva, luma}, "stok berapa") {
		if strings.HasPrefix(spec.Name, "canva") {
			t.Errorf("tool canva ikut terpilih: %s", spec.Name)
		}
	}
}
