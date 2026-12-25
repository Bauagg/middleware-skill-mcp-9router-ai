package clients

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
)

// InputImage adalah gambar bahan untuk membuat gambar baru, mis. foto produk
// asli yang harus tampil apa adanya.
type InputImage struct {
	Data []byte
	MIME string // image/png, image/jpeg, image/webp
}

// DataURI menulis gambar sebagai data URI base64.
func (in InputImage) DataURI() string {
	return "data:" + in.MIME + ";base64," + base64.StdEncoding.EncodeToString(in.Data)
}

// SupportsImageInput melaporkan apakah model gambar 9Router diketahui bisa
// memakai gambar bahan lewat chat completions. Model lain (mis. cx/gpt-image-*)
// hanya membalas teks bila diberi gambar, jadi tidak dicoba.
func SupportsImageInput(model string) bool {
	m := strings.ToLower(model)
	for _, k := range []string{"gemini", "nano-banana", "kontext", "seedream", "qwen-image-edit"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// gambar di jawaban chat: markdown ![..](data:image/...;base64,...) atau URL
var (
	reDataImage = regexp.MustCompile(`data:image/[a-zA-Z+.-]+;base64,[A-Za-z0-9+/=]+`)
	reLinkImage = regexp.MustCompile(`!\[[^\]]*\]\((https?://[^)\s]+)\)`)
)

// Edit membuat satu gambar baru dari prompt dan gambar bahan lewat
// POST /chat/completions 9Router (model gambar yang menerima gambar, mis.
// Gemini). 9Router tidak punya /images/edits.
//
// Chat tidak mengenal ukuran dan model Gemini meniru rasio gambar terakhir yang
// dilampirkan, jadi size ("1080x1920") dikirim sebagai kanvas kosong.
func (c *ImageClient) Edit(ctx context.Context, model, prompt, size string, inputs []InputImage) (*GeneratedImage, error) {
	if canvas, ok := blankCanvas(size); ok {
		prompt += canvasNote
		inputs = append(slices.Clone(inputs), canvas)
	}
	parts := []map[string]any{{"type": "text", "text": prompt}}
	for _, in := range inputs {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": in.DataURI()}})
	}
	body, _ := json.Marshal(map[string]any{
		"model":    model,
		"stream":   false,
		"messages": []map[string]any{{"role": "user", "content": parts}},
	})

	base, err := routerBase(ctx)
	if err != nil {
		return nil, err
	}
	key, err := routerKey(ctx)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+key)

	resp, err := c.http.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("layanan gambar tidak dapat dihubungi: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes*2))
	if err != nil {
		return nil, fmt.Errorf("baca respons layanan gambar: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		msg := snippet(raw)
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			msg = innerMessage(e.Error.Message)
		}
		return nil, &ImageError{Status: resp.StatusCode, Message: msg}
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
				Images  []struct {
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"images"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return nil, fmt.Errorf("respons layanan gambar tidak dikenali: %s", snippet(raw))
	}
	msg := out.Choices[0].Message
	var text string
	if json.Unmarshal(msg.Content, &text) != nil {
		text = string(msg.Content) // content berbentuk array bagian
	}

	img := &GeneratedImage{}
	switch {
	case len(msg.Images) > 0 && strings.HasPrefix(msg.Images[0].ImageURL.URL, "data:"):
		img.Data, err = decodeDataURI(msg.Images[0].ImageURL.URL)
	case reDataImage.MatchString(text):
		img.Data, err = decodeDataURI(reDataImage.FindString(text))
	case len(msg.Images) > 0 && msg.Images[0].ImageURL.URL != "":
		img.Data, err = c.download(ctx, msg.Images[0].ImageURL.URL)
	case reLinkImage.MatchString(text):
		img.Data, err = c.download(ctx, reLinkImage.FindStringSubmatch(text)[1])
	default:
		// model menjawab teks (tidak bisa membuat gambar dari bahan): bukan alasan
		// melewati model ini untuk permintaan lain
		return nil, &ImageError{Status: http.StatusUnprocessableEntity, Message: "model tidak mengembalikan gambar: " + clipText(text, 200)}
	}
	if err != nil {
		return nil, err
	}
	if len(img.Data) > maxImageBytes {
		return nil, errors.New("gambar terlalu besar")
	}
	img.MIME = http.DetectContentType(img.Data)
	if !strings.HasPrefix(img.MIME, "image/") {
		return nil, fmt.Errorf("data dari layanan gambar bukan gambar (%s)", img.MIME)
	}
	return img, nil
}

// EditUpload membuat satu gambar dari prompt dan gambar bahan lewat POST /images/edits (multipart) milik API
// OpenAI. Dipakai saat API-nya dipanggil langsung; lewat 9Router pakai Edit.
func (c *ImageClient) EditUpload(ctx context.Context, model, prompt, size string, inputs []InputImage) (*GeneratedImage, error) {
	base, err := routerBase(ctx)
	if err != nil {
		return nil, err
	}
	key, err := routerKey(ctx)
	if err != nil {
		return nil, err
	}
	body, contentType, err := editForm(model, prompt, size, inputs)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/images/edits", body)
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", contentType)
	hr.Header.Set("Authorization", "Bearer "+key)
	return c.sendImages(ctx, hr)
}

func editForm(model, prompt, size string, inputs []InputImage) (io.Reader, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fields := map[string]string{"model": model, "prompt": prompt, "n": "1"}
	if size != "" {
		fields["size"] = size
	}
	for name, value := range fields {
		if err := w.WriteField(name, value); err != nil {
			return nil, "", err
		}
	}
	for i, in := range inputs {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image[]"; filename="image%d.%s"`, i, strings.TrimPrefix(in.MIME, "image/")))
		h.Set("Content-Type", in.MIME) // OpenAI menolak application/octet-stream
		part, err := w.CreatePart(h)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(in.Data); err != nil {
			return nil, "", err
		}
	}
	return &buf, w.FormDataContentType(), w.Close()
}

func decodeDataURI(uri string) ([]byte, error) {
	i := strings.Index(uri, ";base64,")
	if i < 0 {
		return nil, errors.New("gambar data URI tidak dikenali")
	}
	data, err := base64.StdEncoding.DecodeString(uri[i+len(";base64,"):])
	if err != nil {
		return nil, fmt.Errorf("gambar base64 rusak: %w", err)
	}
	return data, nil
}

func clipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// GenerateWith membuat gambar: dengan gambar bahan lewat Edit, tanpa bahan
// lewat Generate.
func (c *ImageClient) GenerateWith(ctx context.Context, model, prompt, size string, inputs []InputImage) (*GeneratedImage, error) {
	if len(inputs) > 0 {
		return c.Edit(ctx, model, prompt, size, inputs)
	}
	return c.Generate(ctx, model, prompt, size)
}

// AcceptsInputs melaporkan apakah model bisa memakai gambar bahan.
func (c *ImageClient) AcceptsInputs(model string) bool { return SupportsImageInput(model) }

// maxInputImageBytes membatasi satu gambar bahan dari aplikasi lain.
const maxInputImageBytes = 10 << 20

// DecodeInputImage membaca gambar bahan dari data URI atau base64 polos (body JSON aplikasi lain) dan
// memeriksa ukuran & jenisnya dari isi file. label dipakai di pesan error, mis. "images[0]".
func DecodeInputImage(raw, label string) (InputImage, error) {
	if j := strings.Index(raw, ";base64,"); strings.HasPrefix(raw, "data:") && j > 0 {
		raw = raw[j+len(";base64,"):]
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return InputImage{}, fmt.Errorf("%s bukan base64 yang valid", label)
	}
	if len(data) == 0 {
		return InputImage{}, fmt.Errorf("%s kosong", label)
	}
	if len(data) > maxInputImageBytes {
		return InputImage{}, fmt.Errorf("%s lebih dari %d MB", label, maxInputImageBytes>>20)
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/webp":
		return InputImage{Data: data, MIME: mime}, nil
	}
	return InputImage{}, fmt.Errorf("%s harus PNG, JPEG, atau WebP", label)
}
