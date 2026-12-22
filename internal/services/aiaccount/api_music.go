package aiaccount

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
)

const (
	maxMusicBody        = 64 << 10
	maxMusicPromptRunes = 1500
)

// musicGenerationsBody adalah body POST /v1/music/generations.
type musicGenerationsBody struct {
	// Prompt: suasana musik, mis. "warm romantic acoustic guitar and soft piano, slow tempo".
	Prompt string `json:"prompt"`
}

// MusicGenerations menangani POST /v1/music/generations dari aplikasi lain (mis. backsound video Luma): satu musik
// instrumental dibuat dengan akun AI user (Gemini Lyria). File musiknya tidak disimpan di middleware: dikirim
// langsung di jawaban sebagai base64 (b64_json) beserta tipenya (audio/..., atau video/mp4 bila diberi sampul).
func (h *Controller) MusicGenerations(c *gin.Context) {
	fail := func(status int, msg, typ string) {
		c.Data(status, "application/json", clients.OpenAIErrorBody(msg, typ))
	}
	if !h.service.Enabled() {
		fail(http.StatusServiceUnavailable, "akun AI middleware tidak aktif, musik tidak bisa dibuat", "server_error")
		return
	}

	var req musicGenerationsBody
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxMusicBody)).Decode(&req); err != nil {
		fail(http.StatusBadRequest, "body bukan JSON yang valid", "invalid_request_error")
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		fail(http.StatusBadRequest, "field prompt wajib diisi", "invalid_request_error")
		return
	}
	if r := []rune(prompt); len(r) > maxMusicPromptRunes {
		prompt = string(r[:maxMusicPromptRunes])
	}

	ctx := c.Request.Context()
	music, err := h.service.GenerateMusic(ctx, prompt)
	if err != nil {
		if ctx.Err() != nil {
			return // client memutus koneksi
		}
		switch {
		case errors.Is(err, errNoAccount):
			fail(http.StatusBadRequest, "belum ada akun AI yang bisa membuat musik: tambahkan akun Gemini di menu Akun AI, atau tunggu limitnya pulih", "no_music_account")
		case errors.Is(err, ErrUsageLimit):
			fail(http.StatusTooManyRequests, "limit musik akun Gemini habis, coba lagi nanti", "usage_limit")
		default:
			fail(http.StatusBadGateway, "gagal membuat musik: "+err.Error(), "upstream_error")
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"created": time.Now().Unix(),
		"model":   music.Provider + " (akun " + music.Account + ")",
		"data":    []gin.H{{"b64_json": base64.StdEncoding.EncodeToString(music.Data), "mime_type": music.MIME, "size_bytes": len(music.Data)}},
	})
}
