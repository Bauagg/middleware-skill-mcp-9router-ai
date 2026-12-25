package aiaccount

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
)

// claudeMaxTokens membatasi satu jawaban Claude, termasuk proses berpikirnya.
const claudeMaxTokens = 16_000

// claudeDriver memakai API resmi Anthropic dengan API key dari Claude Console. Claude tidak membuat gambar.
type claudeDriver struct{}

func (claudeDriver) Info() DriverInfo {
	return DriverInfo{
		Key:         "claude_api",
		Name:        "Claude (API Anthropic)",
		Description: "Claude untuk teks lewat API key dari platform.claude.com. Biaya mengikuti pemakaian API Anthropic, terpisah dari langganan Claude Pro atau Max.",
		Auth:        AuthAPIKey,
		Text:        true,

		ModelFields:      true,
		DefaultChatModel: "claude-opus-5-6",

		Builtin: true,
	}
}

func (claudeDriver) Open(p *Provider, secret map[string]string) Session {
	key := secret[secretAPIKey]
	opts := []option.RequestOption{
		// key milik user, jadi setelan ANTHROPIC_* di server tidak boleh ikut dipakai
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(key),
		// satu kali ulang saja: satu akun hanya punya chatAttemptTimeout sebelum akun lain dicoba
		option.WithMaxRetries(1),
	}
	if p.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(p.BaseURL))
	}
	return &claudeSession{client: anthropic.NewClient(opts...), model: p.ChatModel, key: key}
}

type claudeSession struct {
	noVideo
	client     anthropic.Client
	model, key string
}

// Check membaca daftar model: key yang ditolak berarti ErrAuth. Tidak memakai token.
func (c *claudeSession) Check(ctx context.Context) error {
	_, err := c.client.Models.List(ctx, anthropic.ModelListParams{Limit: anthropic.Int(1)})
	return claudeErr(err)
}

// Refresh: API key tidak kedaluwarsa sendiri, tidak perlu dijaga.
func (c *claudeSession) Refresh(context.Context) error { return nil }

func (c *claudeSession) Secret() (map[string]string, bool) {
	return map[string]string{secretAPIKey: c.key}, false
}

func (c *claudeSession) Image(context.Context, string, string) (*clients.GeneratedImage, error) {
	return nil, ErrUnsupported
}

func (c *claudeSession) Chat(ctx context.Context, messages []clients.ChatMessage) (string, error) {
	system, turns := claudeMessages(messages)
	if len(turns) == 0 {
		return "", errors.New("tidak ada pesan untuk dijawab")
	}
	resp, err := c.client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model:     c.model,
		MaxTokens: claudeMaxTokens,
		System:    system,
		Messages:  turns,
		// satu pertanyaan dikirim beberapa kali bersama hasil datanya: bagian yang sama dibaca dari cache, jauh lebih murah
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		// pertanyaan wajar yang tertahan pengaman model dijawab model lain di permintaan yang sama
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	})
	if err != nil {
		return "", claudeErr(err)
	}
	if resp.StopReason == anthropic.BetaStopReasonRefusal {
		return "", errors.New("Claude menolak menjawab pertanyaan ini")
	}
	var text strings.Builder
	for _, block := range resp.Content {
		if b, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(b.Text)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", errors.New("Claude tidak mengembalikan jawaban")
	}
	return text.String(), nil
}

// claudeMessages memisahkan instruksi system dari percakapan, seperti yang diminta API Anthropic.
func claudeMessages(messages []clients.ChatMessage) ([]anthropic.BetaTextBlockParam, []anthropic.BetaMessageParam) {
	var system []anthropic.BetaTextBlockParam
	var turns []anthropic.BetaMessageParam
	for _, m := range messages {
		if strings.TrimSpace(m.Content) == "" {
			continue // API menolak blok teks kosong
		}
		block := anthropic.NewBetaTextBlock(m.Content)
		switch m.Role {
		case "system", "developer":
			system = append(system, anthropic.BetaTextBlockParam{Text: m.Content})
		case "assistant":
			if len(turns) == 0 {
				continue // percakapan harus dimulai dari user
			}
			turns = append(turns, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: []anthropic.BetaContentBlockParamUnion{block}}})
		default:
			turns = append(turns, anthropic.NewBetaUserMessage(block))
		}
	}
	return system, turns
}

// claudeErr menerjemahkan kesalahan API Anthropic ke kesalahan Service.
func claudeErr(err error) error {
	var api *anthropic.Error
	if !errors.As(err, &api) {
		return err
	}
	short := fmt.Errorf("API Claude menjawab %d (%s)", api.StatusCode, api.Type())
	switch {
	case api.StatusCode == http.StatusUnauthorized, api.StatusCode == http.StatusForbidden:
		return classify(ErrAuth, errKeyRejected)
	case api.StatusCode == http.StatusPaymentRequired, api.ErrorCode() == anthropic.ErrorCodeEnforcedSpendLimitReached:
		return classify(ErrUsageLimit, short)
	case api.StatusCode == http.StatusTooManyRequests, api.StatusCode >= http.StatusInternalServerError:
		// batas per menit pulih sendiri, jadi key tidak diistirahatkan seperti saat saldo habis
		return classify(ErrTemporary, short)
	}
	return short
}
