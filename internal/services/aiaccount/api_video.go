package aiaccount

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

const (
	maxVideoBody   = 60 << 20 // beberapa gambar bahan dalam base64
	maxVideoInputs = 4
)

// videoGenerationsBody adalah body POST /v1/videos/generations.
type videoGenerationsBody struct {
	Prompt string `json:"prompt"`
	// Images: gambar bahan (data URI atau base64), mis. foto produk yang harus tampil apa adanya. Opsional.
	Images []string `json:"images"`
}

// VideoGenerations menangani POST /v1/videos/generations dari aplikasi lain (mis. Luma): satu video pendek
// dibuat dengan akun AI user (Gemini Veo), disimpan, dan dicatat sehingga tampil di Galeri Video. Hanya satu
// video sekaligus per user (409 bila yang lain masih dibuat). Jawaban berisi url & file_name video; filenya
// diambil client lewat GET /videos/<file_name>.
func (h *Controller) VideoGenerations(c *gin.Context) {
	fail := func(status int, msg, typ string) {
		c.Data(status, "application/json", clients.OpenAIErrorBody(msg, typ))
	}
	if !h.service.Enabled() {
		fail(http.StatusServiceUnavailable, "akun AI middleware tidak aktif, video tidak bisa dibuat", "server_error")
		return
	}

	var req videoGenerationsBody
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxVideoBody)).Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(http.StatusRequestEntityTooLarge, "body request terlalu besar", "invalid_request_error")
			return
		}
		fail(http.StatusBadRequest, "body bukan JSON yang valid", "invalid_request_error")
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		fail(http.StatusBadRequest, "field prompt wajib diisi", "invalid_request_error")
		return
	}
	if r := []rune(prompt); len(r) > maxVideoPromptRunes {
		prompt = string(r[:maxVideoPromptRunes])
	}
	if len(req.Images) > maxVideoInputs {
		fail(http.StatusBadRequest, "maksimal "+strconv.Itoa(maxVideoInputs)+" gambar bahan", "invalid_request_error")
		return
	}
	inputs := make([]clients.InputImage, 0, len(req.Images))
	for i, raw := range req.Images {
		in, err := clients.DecodeInputImage(raw, "images["+strconv.Itoa(i)+"]")
		if err != nil {
			fail(http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		inputs = append(inputs, in)
	}

	ctx := c.Request.Context()
	video, err := h.service.GenerateVideo(ctx, userctx.From(ctx), prompt, inputs)
	if err != nil {
		if ctx.Err() != nil {
			return // client memutus koneksi
		}
		switch {
		case errors.Is(err, ErrVideoBusy):
			fail(http.StatusConflict, err.Error(), "video_busy")
		case errors.Is(err, errNoAccount):
			fail(http.StatusBadRequest, "belum ada akun AI yang bisa membuat video: tambahkan akun Gemini di menu Akun AI, atau tunggu limitnya pulih", "no_video_account")
		case errors.Is(err, ErrUsageLimit):
			fail(http.StatusTooManyRequests, "limit video akun Gemini habis, coba lagi nanti", "usage_limit")
		default:
			fail(http.StatusBadGateway, "gagal membuat video: "+err.Error(), "upstream_error")
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"created": time.Now().Unix(),
		"model":   video.Provider + " (akun " + video.Account + ")",
		"data":    []gin.H{{"url": video.URL, "file_name": video.FileName, "size_bytes": video.SizeBytes}},
	})
}
