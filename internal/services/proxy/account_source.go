package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// SourceHeader di request memilih siapa yang menjawab chat. Aplikasi yang
// 9Router-nya dipakai banyak user (mis. Luma) memakainya supaya user yang sudah
// menghubungkan akun AI tidak menghabiskan kuota 9Router bersama.
// Di respons, isinya SourceAccount bila yang menjawab akun AI user.
const SourceHeader = "X-AI-Source"

const (
	SourceAccountFirst = "account-first" // akun AI user dulu, 9Router sebagai cadangan
	SourceAccountOnly  = "account-only"  // hanya akun AI user, 9Router tidak pernah dipanggil
	SourceAccount      = "account"
)

// Jenis error khusus account-only, supaya aplikasi bisa membedakan user yang
// belum menghubungkan akun dari akun yang sedang tidak bisa menjawab.
const (
	errTypeNoAccount    = "no_ai_account"
	errTypeAccountLimit = "ai_account_limit"
	errTypeAccountError = "ai_account_error"
)

// AccountTurn melaporkan apakah chat ini dijawab akun AI user lebih dulu.
func (s *Service) AccountTurn(ctx context.Context, source string, raw []byte) bool {
	switch source {
	case SourceAccountOnly:
		return true
	case SourceAccountFirst:
		// akun AI hanya menerima teks, jadi chat bergambar lebih baik dijawab 9Router
		return s.Fallback != nil && !chatHasImage(raw) && s.Fallback.CanChat(ctx)
	}
	return false
}

// withoutRouter membuang key 9Router dari context: panggilan turunan (pemilih
// skill cadangan, ekstraksi memori) tidak ikut memakai kuotanya.
func withoutRouter(ctx context.Context) context.Context { return userctx.WithRouterKey(ctx, "") }

// ChatWithAccount menjawab chat dengan akun AI user. false berarti akunnya
// gagal dan belum ada yang dikirim ke client, jadi 9Router boleh menjawab
// (hanya account-first).
func (s *Service) ChatWithAccount(w http.ResponseWriter, r *http.Request, p *Prepared, source string) (clients.Result, bool) {
	ctx := withoutRouter(r.Context())
	only := source == SourceAccountOnly
	if only && (s.Fallback == nil || !s.Fallback.CanChat(ctx)) {
		if s.Fallback != nil && s.Fallback.HasAccount(ctx) {
			return failAccount(w, p, http.StatusTooManyRequests, "limit akun AI sedang habis, coba lagi nanti", errTypeAccountLimit), true
		}
		return failAccount(w, p, http.StatusPaymentRequired, "belum ada akun AI yang terhubung", errTypeNoAccount), true
	}

	var body struct {
		Messages []json.RawMessage `json:"messages"`
	}
	_ = json.Unmarshal(p.Body, &body)
	// tanpa stream: respons baru ditulis setelah jawabannya pasti ada
	text, model, err := s.fallbackAnswer(ctx, &toolWriter{}, p, chatMessages(body.Messages))
	if err != nil {
		if ctx.Err() != nil {
			return clients.Result{Aborted: true}, true
		}
		logger.Warn("akun AI user gagal menjawab chat", zap.String("source", source), zap.Error(err))
		p.ToolCalls, p.ToolSteps = nil, 0
		if !only {
			return clients.Result{}, false
		}
		if !s.Fallback.CanChat(ctx) {
			return failAccount(w, p, http.StatusTooManyRequests, err.Error(), errTypeAccountLimit), true
		}
		return failAccount(w, p, http.StatusBadGateway, err.Error(), errTypeAccountError), true
	}

	markAccount(w)
	out := newToolWriter(w, p.Stream, p.Model)
	defer out.stop()
	out.text(text)
	out.finish(model, text, "stop", nil, false)
	return clients.Result{Status: http.StatusOK}, true
}

func failAccount(w http.ResponseWriter, p *Prepared, status int, msg, typ string) clients.Result {
	out := newToolWriter(w, p.Stream, p.Model)
	defer out.stop()
	out.fail(status, msg, typ)
	return clients.Result{Status: status}
}

// markAccount menandai respons yang dijawab akun AI user. Pada stream yang
// sudah berjalan header-nya terlambat dan diabaikan.
func markAccount(w http.ResponseWriter) { w.Header().Set(SourceHeader, SourceAccount) }

func chatHasImage(raw []byte) bool {
	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if !strings.Contains(string(raw), "image_url") || json.Unmarshal(raw, &body) != nil {
		return false
	}
	for _, m := range body.Messages {
		if hasImage(m.Content) {
			return true
		}
	}
	return false
}
