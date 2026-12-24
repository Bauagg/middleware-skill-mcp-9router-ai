package proxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/attachment"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// maxBodyBytes membatasi body chat completions yang dibaca ke memori
// (body harus dibaca penuh karena perlu diubah). Cukup untuk beberapa
// lampiran gambar/file dalam base64.
const maxBodyBytes = 50 << 20

// Images membuat gambar untuk POST /v1/images/generations dan
// /v1/images/edits lalu menyimpannya ke Galeri Gambar; imagegen.Controller
// memenuhinya. Generations false berarti request diteruskan polos ke 9Router.
type Images interface {
	Generations(c *gin.Context) bool
	Edits(c *gin.Context)
}

// Videos membuat video untuk POST /v1/videos/generations (Gemini Veo) dan musik untuk POST /v1/music/generations
// (Gemini Lyria) dengan akun AI user; aiaccount.Controller memenuhinya.
type Videos interface {
	VideoGenerations(c *gin.Context)
	MusicGenerations(c *gin.Context)
}

// Controller menangani request HTTP untuk proxy.
type Controller struct {
	service *Service
	images  Images // boleh nil (gambar diteruskan polos)
	videos  Videos // boleh nil (endpoint video & musik tidak tersedia)
}

// NewController membuat controller proxy.
func NewController(service *Service, images Images, videos Videos) *Controller {
	return &Controller{service: service, images: images, videos: videos}
}

// Handle menangani semua request /v1/*. POST /v1/chat/completions disisipi
// skill lebih dulu; POST /v1/images/generations dan /v1/images/edits dibuat
// dan disimpan ke Galeri; POST /v1/videos/generations dibuat akun AI user (Veo)
// dan disimpan ke Galeri Video; POST /v1/music/generations dibuat akun AI user (Lyria); path lain diteruskan
// polos ke 9Router.
func (h *Controller) Handle(c *gin.Context) {
	// key 9Router milik user wajib untuk semua /v1/*: middleware tidak
	// memakai key-nya sendiri untuk request client
	key := userctx.RouterKeyFromHeader(c)
	if key == "" {
		c.Data(http.StatusUnauthorized, "application/json", clients.OpenAIErrorBody(
			"header "+userctx.RouterKeyHeader+" wajib diisi dengan key 9Router milikmu", "invalid_api_key"))
		return
	}
	// alamat 9Router juga milik user: setiap user punya domain 9Router sendiri
	base, err := clients.ParseRouterURL(userctx.RouterURLFromHeader(c))
	if err != nil {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody(
			"header "+userctx.RouterURLHeader+" wajib berisi alamat 9Router milikmu, mis. https://host/v1: "+err.Error(),
			"invalid_request_error"))
		return
	}
	c.Request = c.Request.WithContext(userctx.WithRouterURL(userctx.WithRouterKey(c.Request.Context(), key), base))

	if c.Request.Method == http.MethodPost && c.Param("path") == "/images/generations" && h.images != nil && h.images.Generations(c) {
		return
	}
	if c.Request.Method == http.MethodPost && c.Param("path") == "/images/edits" && h.images != nil {
		h.images.Edits(c)
		return
	}
	if c.Request.Method == http.MethodPost && c.Param("path") == "/videos/generations" && h.videos != nil {
		h.videos.VideoGenerations(c)
		return
	}
	if c.Request.Method == http.MethodPost && c.Param("path") == "/music/generations" && h.videos != nil {
		h.videos.MusicGenerations(c)
		return
	}

	if c.Request.Method != http.MethodPost || c.Param("path") != "/chat/completions" {
		h.service.Forward(c.Writer, c.Request)
		return
	}

	// chat wajib membawa user_id: memori, gambar, log, dan MCP dipisah per user
	// user dari token login bila ada, selain itu dari header X-User-Id
	user := userctx.Resolve(c)
	if !userctx.Valid(user) {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody(
			"header "+userctx.Header+" wajib diisi (huruf, angka, . _ @ : -, maks 128)", "invalid_request_error"))
		return
	}
	ctx := userctx.With(c.Request.Context(), user)
	// header request ini ikut dibawa: server MCP dengan forward_headers (mis. Luma) menerimanya per panggilan tool
	c.Request = c.Request.WithContext(userctx.WithRequestHeader(ctx, c.Request.Header.Clone()))

	start := time.Now()
	source := strings.TrimSpace(c.GetHeader(SourceHeader))

	prepared, byAccount, ok := h.injectSkill(c, source)
	if !ok {
		return
	}
	if byAccount {
		if result, done := h.service.ChatWithAccount(c.Writer, c.Request, prepared, source); done {
			h.service.RecordUsage(prepared, result, time.Since(start))
			h.service.Learn(withoutRouter(c.Request.Context()), prepared)
			return
		}
	}

	// dengan tool MCP, middleware menjalankan putaran panggil-tool sendiri;
	// tanpa tool, request diteruskan (dan di-stream) apa adanya
	var result clients.Result
	if len(prepared.ToolNames) > 0 {
		result = h.service.RunWithTools(c.Writer, c.Request, prepared)
	} else {
		result = h.service.ForwardChat(c.Writer, c.Request, prepared)
	}
	h.service.RecordUsage(prepared, result, time.Since(start))
	h.service.Learn(c.Request.Context(), prepared)
}

// injectSkill membaca body, menyisipkan skill, lalu menggantinya pada request.
// byAccount: chat ini dijawab akun AI user lebih dulu (lihat SourceHeader).
// ok false bila body tidak bisa dibaca (respons error sudah dikirim).
func (h *Controller) injectSkill(c *gin.Context, source string) (prepared *Prepared, byAccount, ok bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes))
	if err != nil {
		status, msg := http.StatusBadRequest, "Body request tidak bisa dibaca"
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			status, msg = http.StatusRequestEntityTooLarge, "Body request terlalu besar"
		}
		c.Data(status, "application/json", clients.OpenAIErrorBody(msg, "invalid_request_error"))
		c.Abort()
		return nil, false, false
	}

	// lampiran file (PDF, Word, Excel, CSV, ...) dibaca menjadi teks;
	// gambar diteruskan apa adanya ke model
	if expanded, n, err := attachment.Expand(raw); err == nil && n > 0 {
		raw = expanded
		logger.Info("lampiran file dibaca menjadi teks", zap.Int("files", n))
	}

	// bila error, prepared tetap berisi body asli (dan model/stream yang terbaca)
	meta := RequestMeta{
		UserID:         userctx.From(c.Request.Context()),
		ConversationID: c.GetHeader("X-Conversation-Id"),
	}
	ctx := c.Request.Context()
	if byAccount = h.service.AccountTurn(ctx, source, raw); byAccount {
		ctx = withoutRouter(ctx)
	}
	prepared, err = h.service.Prepare(ctx, raw, meta)
	if errors.Is(err, ErrModelRequired) {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody(
			"field model wajib diisi dengan model 9Router milikmu", "invalid_request_error"))
		c.Abort()
		return nil, false, false
	}
	if err != nil {
		// skill hanya bonus: request tetap diteruskan apa adanya
		logger.Warn("skill tidak disisipkan, request diteruskan tanpa perubahan", zap.Error(err))
	}

	// ekstraksi memori setelah respons memakai model yang sama dengan chat ini
	c.Request = c.Request.WithContext(userctx.WithRouterModel(c.Request.Context(), prepared.Model))
	c.Request.Body = io.NopCloser(bytes.NewReader(prepared.Body))
	c.Request.ContentLength = int64(len(prepared.Body))
	c.Request.Header.Set("Content-Length", strconv.Itoa(len(prepared.Body)))

	if len(prepared.ToolNames) > 0 {
		c.Header("X-MCP-Tools", strconv.Itoa(len(prepared.ToolNames)))
	}
	if prepared.Skill != "" {
		c.Header("X-Skill", headerSafe(prepared.Skill))
		logger.Info("skill disisipkan", zap.String("skill", prepared.Skill), zap.Float64("score", prepared.Score))
	}
	return prepared, byAccount, true
}

// headerSafe membuang karakter yang tidak boleh ada di nilai header.
func headerSafe(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
}
