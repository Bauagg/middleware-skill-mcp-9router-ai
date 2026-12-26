package proxy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/pkg/llmtool"
	"github.com/Bauagg/middleware-skill-ai/internal/services/skillcache"
	"github.com/Bauagg/middleware-skill-ai/internal/services/skillindex"
)

func userMessage(content string) []map[string]json.RawMessage {
	raw, _ := json.Marshal(content)
	return []map[string]json.RawMessage{{"role": json.RawMessage(`"user"`), "content": raw}}
}

func TestIsSmallTalk(t *testing.T) {
	yes := []string{"Hallo", "halooo", "Hai kak!", "pagi", "Selamat malam", "Assalamualaikum", "apa kabar?", "Terima kasih banyak ya", "makasih 🙏", "tes"}
	no := []string{"", "ya", "oke", "lanjut", "gimana", "halo, berapa stok ayam?", "makasih, sekarang cek promo", "produk", "harga siang", "tes stok"}
	for _, m := range yes {
		if !isSmallTalk(userMessage(m)) {
			t.Errorf("%q harus dianggap basa-basi", m)
		}
	}
	for _, m := range no {
		if isSmallTalk(userMessage(m)) {
			t.Errorf("%q bukan basa-basi", m)
		}
	}

	chat := append([]map[string]json.RawMessage{
		{"role": json.RawMessage(`"assistant"`), "content": json.RawMessage(`"Mau dijadwalkan pagi atau sore?"`)},
	}, userMessage("pagi")...)
	if isSmallTalk(chat) {
		t.Error("jawaban atas pertanyaan AI bukan basa-basi")
	}

	image := []map[string]json.RawMessage{{"role": json.RawMessage(`"user"`),
		"content": json.RawMessage(`[{"type":"text","text":"halo"},{"type":"image_url","image_url":{"url":"x"}}]`)}}
	if isSmallTalk(image) {
		t.Error("pesan bergambar bukan basa-basi")
	}
}

type countingTools struct{ selected int }

func (c *countingTools) Select(context.Context, string) []llmtool.Spec {
	c.selected++
	return []llmtool.Spec{{Name: "luma__data_query", Definition: json.RawMessage(`{"type":"function"}`)}}
}
func (c *countingTools) Has(context.Context, string) bool { return true }
func (c *countingTools) Call(context.Context, string, string) llmtool.Result {
	return llmtool.Result{}
}

// Cache dan Selector yang ditanam nil: basa-basi tidak boleh menyentuhnya.
type untouchedCache struct{ Cache }
type untouchedSelector struct{ Selector }

func TestPrepareSmallTalkInjectsNothing(t *testing.T) {
	tools := &countingTools{}
	s := NewService(Deps{Cache: untouchedCache{}, Selector: untouchedSelector{}, Tools: tools})
	raw := `{"model":"m","stream":false,"messages":[{"role":"user","content":"Berapa stok ayam?"},{"role":"assistant","content":"10 kg."},{"role":"user","content":"makasih"}]}`
	p, err := s.Prepare(context.Background(), []byte(raw), RequestMeta{UserID: "u"})
	if err != nil || string(p.Body) != raw || len(p.ToolNames) != 0 || tools.selected != 0 {
		t.Fatalf("basa-basi harus diteruskan apa adanya: err=%v tools=%v body=%s", err, p.ToolNames, p.Body)
	}
}

type emptyCache struct{ Cache }

func (emptyCache) GetSelection(context.Context, string, string) (skillcache.Selection, skillcache.State) {
	return skillcache.Selection{}, skillcache.Off
}
func (emptyCache) GetSession(context.Context, string) (string, skillcache.State) {
	return "", skillcache.Off
}

type noSkill struct{ Selector }

func (noSkill) Version() string { return "v" }
func (noSkill) Select(context.Context, string) skillindex.Selection {
	return skillindex.Selection{}
}
func (noSkill) Choose(skillindex.Selection, string) (*skillindex.Match, skillindex.Decision) {
	return nil, skillindex.DecisionNone
}

func TestPrepareQuestionStillGetsTools(t *testing.T) {
	s := NewService(Deps{Cache: emptyCache{}, Selector: noSkill{}, Tools: &countingTools{}})
	p, err := s.Prepare(context.Background(), []byte(`{"model":"m","messages":[{"role":"user","content":"Halo, berapa stok ayam?"}]}`), RequestMeta{UserID: "u"})
	if err != nil || len(p.ToolNames) != 1 || !strings.Contains(string(p.Body), `"tools"`) {
		t.Fatalf("pertanyaan data harus membawa tool: err=%v tools=%v", err, p.ToolNames)
	}
}
