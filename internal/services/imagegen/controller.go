package imagegen

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/apperror"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/response"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

const (
	defaultLimit = 20
	maxLimit     = 100

	// maxGenerationsBody membatasi body POST /v1/images/generations (hanya teks prompt)
	maxGenerationsBody = 1 << 20

	// gambar bahan POST /v1/images/edits: jumlah, ukuran per gambar, dan body
	// (base64 membuat JSON ~4/3 kali ukuran file)
	maxEditInputs     = 6
	maxEditInputBytes = 10 << 20
	maxEditsBody      = 90 << 20
)

// Controller menangani request HTTP untuk gambar hasil generate.
type Controller struct {
	service *Service
}

// NewController membuat controller.
func NewController(service *Service) *Controller {
	return &Controller{service: service}
}

// Serve menangani GET /images/:file. Nama file acak dan isinya tidak pernah
// berubah, jadi boleh di-cache lama oleh browser/aplikasi chat.
func (h *Controller) Serve(c *gin.Context) {
	p, ok := h.service.FilePath(c.Param("file"))
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	c.Header("X-Content-Type-Options", "nosniff")
	c.File(p)
}

// List menangani GET /api/images?q=...&page=1&limit=20
func (h *Controller) List(c *gin.Context) {
	page, err := intQuery(c, "page", 1, 1, math.MaxInt32)
	if err != nil {
		apperror.Handle(c, err)
		return
	}
	limit, err := intQuery(c, "limit", defaultLimit, 1, maxLimit)
	if err != nil {
		apperror.Handle(c, err)
		return
	}

	rows, total, err := h.service.List(ListFilter{UserID: userctx.Scope(c.Request.Context()), Query: strings.TrimSpace(c.Query("q")), Page: page, Limit: limit})
	if err != nil {
		apperror.Handle(c, err)
		return
	}
	response.Paginated(c, rows, response.Meta{
		Page:       page,
		Limit:      limit,
		Total:      int(total),
		TotalPages: int(math.Ceil(float64(total) / float64(limit))),
	}, "Berhasil mengambil daftar gambar")
}

// Get menangani GET /api/images/:id.
func (h *Controller) Get(c *gin.Context) {
	row, err := h.service.Get(userctx.Scope(c.Request.Context()), c.Param("id"))
	if err != nil {
		apperror.Handle(c, err)
		return
	}
	response.Success(c, row, "Berhasil mengambil gambar")
}

// Generations menangani POST /v1/images/generations dari aplikasi lain (mis.
// Luma). Gambar dibuat dengan model akun user, urutan dan jeda model yang
// menolak sama seperti tool generate_image, lalu disimpan dan dicatat sehingga
// ikut tampil di Galeri Gambar. Mengembalikan false bila request diteruskan
// polos ke 9Router (n > 1 atau pembuat gambar mati); body request dipulihkan.
func (h *Controller) Generations(c *gin.Context) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxGenerationsBody))
	if err != nil {
		status, msg := http.StatusBadRequest, "Body request tidak bisa dibaca"
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			status, msg = http.StatusRequestEntityTooLarge, "Body request terlalu besar"
		}
		c.Data(status, "application/json", clients.OpenAIErrorBody(msg, "invalid_request_error"))
		return true
	}
	var req generationsBody
	if err := json.Unmarshal(raw, &req); err != nil {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody("body bukan JSON yang valid", "invalid_request_error"))
		return true
	}
	// Galeri mencatat satu gambar per request: permintaan banyak gambar diteruskan polos
	if req.N > 1 || !h.service.Enabled() {
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		c.Request.ContentLength = int64(len(raw))
		return false
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody("field prompt wajib diisi", "invalid_request_error"))
		return true
	}

	h.create(c, CreateRequest{Model: req.Model, Prompt: prompt, Size: strings.TrimSpace(req.Size), Alt: req.Alt}, req.ResponseFormat)
	return true
}

// Edits menangani POST /v1/images/edits: gambar baru dari prompt dan gambar
// bahan (mis. foto produk asli yang harus tampil apa adanya). 9Router tidak
// punya endpoint ini, jadi selalu dikerjakan middleware: akun AI user (Gemini)
// lebih dulu, lalu model 9Router yang bisa memakai bahan. Hasilnya disimpan ke
// Galeri seperti generations. Body boleh JSON ({"images": ["data:image/...;base64,..."]})
// atau multipart ala OpenAI (file "image" / "image[]").
func (h *Controller) Edits(c *gin.Context) {
	if !h.service.Enabled() {
		c.Data(http.StatusServiceUnavailable, "application/json", clients.OpenAIErrorBody("pembuat gambar middleware tidak aktif", "server_error"))
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxEditsBody)

	var (
		req    generationsBody
		inputs []clients.InputImage
		err    error
	)
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		req, inputs, err = editsFromMultipart(c)
	} else {
		req, inputs, err = editsFromJSON(c)
	}
	if err != nil {
		status := http.StatusBadRequest
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			status, err = http.StatusRequestEntityTooLarge, errors.New("body request terlalu besar")
		}
		c.Data(status, "application/json", clients.OpenAIErrorBody(err.Error(), "invalid_request_error"))
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody("field prompt wajib diisi", "invalid_request_error"))
		return
	}
	if len(inputs) == 0 || len(inputs) > maxEditInputs {
		c.Data(http.StatusBadRequest, "application/json", clients.OpenAIErrorBody(
			"kirim 1-"+strconv.Itoa(maxEditInputs)+" gambar bahan", "invalid_request_error"))
		return
	}
	h.create(c, CreateRequest{Model: req.Model, Prompt: prompt, Size: strings.TrimSpace(req.Size), Alt: req.Alt, Inputs: inputs}, req.ResponseFormat)
}

// editsFromJSON membaca body JSON: images berisi data URI atau base64 polos.
func editsFromJSON(c *gin.Context) (generationsBody, []clients.InputImage, error) {
	var req struct {
		generationsBody
		Images []string `json:"images"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return req.generationsBody, nil, err
		}
		return req.generationsBody, nil, errors.New("body bukan JSON yang valid")
	}
	inputs := make([]clients.InputImage, 0, len(req.Images))
	for i, raw := range req.Images {
		if j := strings.Index(raw, ";base64,"); strings.HasPrefix(raw, "data:") && j > 0 {
			raw = raw[j+len(";base64,"):]
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
		if err != nil {
			return req.generationsBody, nil, errors.New("images[" + strconv.Itoa(i) + "] bukan base64 yang valid")
		}
		in, err := inputImage(data, "images["+strconv.Itoa(i)+"]")
		if err != nil {
			return req.generationsBody, nil, err
		}
		inputs = append(inputs, in)
	}
	return req.generationsBody, inputs, nil
}

// editsFromMultipart membaca form ala OpenAI images/edits.
func editsFromMultipart(c *gin.Context) (generationsBody, []clients.InputImage, error) {
	var req generationsBody
	form, err := c.MultipartForm()
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return req, nil, err
		}
		return req, nil, errors.New("form multipart tidak bisa dibaca")
	}
	value := func(k string) string {
		if v := form.Value[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	req.Model, req.Prompt, req.Size, req.Alt, req.ResponseFormat = value("model"), value("prompt"), value("size"), value("alt"), value("response_format")

	files := append(form.File["image"], form.File["image[]"]...)
	inputs := make([]clients.InputImage, 0, len(files))
	for _, fh := range files {
		f, err := fh.Open()
		if err != nil {
			return req, nil, errors.New("file " + fh.Filename + " tidak bisa dibuka")
		}
		data, err := io.ReadAll(io.LimitReader(f, maxEditInputBytes+1))
		f.Close()
		if err != nil {
			return req, nil, errors.New("file " + fh.Filename + " tidak bisa dibaca")
		}
		in, err := inputImage(data, fh.Filename)
		if err != nil {
			return req, nil, err
		}
		inputs = append(inputs, in)
	}
	return req, inputs, nil
}

// inputImage memeriksa satu gambar bahan: ukuran dan jenisnya dari isi file.
func inputImage(data []byte, label string) (clients.InputImage, error) {
	if len(data) == 0 {
		return clients.InputImage{}, errors.New(label + " kosong")
	}
	if len(data) > maxEditInputBytes {
		return clients.InputImage{}, errors.New(label + " lebih dari " + strconv.Itoa(maxEditInputBytes>>20) + " MB")
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/webp":
		return clients.InputImage{Data: data, MIME: mime}, nil
	}
	return clients.InputImage{}, errors.New(label + " harus PNG, JPEG, atau WebP")
}

// create membuat gambar, lalu menjawab dalam format OpenAI.
func (h *Controller) create(c *gin.Context, req CreateRequest, responseFormat string) {
	ctx := c.Request.Context()
	res, err := h.service.Create(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return // client memutus koneksi
		}
		// 401 dari 9Router tidak diteruskan: bagi client, 401 berarti secret key middleware-nya ditolak
		status := http.StatusBadGateway
		var ie *clients.ImageError
		if errors.As(err, &ie) && ie.Status >= 400 && ie.Status < 600 && ie.Status != http.StatusUnauthorized {
			status = ie.Status
		}
		c.Data(status, "application/json", clients.OpenAIErrorBody("gagal membuat gambar: "+err.Error(), "upstream_error"))
		return
	}

	item := gin.H{}
	if res.URL != "" {
		item["url"] = res.URL
	}
	if responseFormat != "url" || res.URL == "" {
		item["b64_json"] = base64.StdEncoding.EncodeToString(res.Image.Data)
	}
	if res.Image.RevisedPrompt != "" {
		item["revised_prompt"] = res.Image.RevisedPrompt
	}
	c.JSON(http.StatusOK, gin.H{"created": time.Now().Unix(), "model": res.Model, "data": []gin.H{item}})
}

// intQuery membaca query param angka dengan nilai bawaan dan rentang.
func intQuery(c *gin.Context, key string, def, min, max int) (int, error) {
	raw := c.Query(key)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0, apperror.NewBadRequest("Validasi gagal",
			response.FieldError{Field: key, Message: key + " harus angka " + strconv.Itoa(min) + "-" + strconv.Itoa(max)})
	}
	return n, nil
}
