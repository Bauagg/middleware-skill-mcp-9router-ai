package geminiweb

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Kode kesalahan Gemini di dalam respons (bukan status HTTP).
const (
	codeTemporary     = 1013
	codeUsageLimit    = 1037
	codeModelMismatch = 1050
	codeModelInvalid  = 1052
	codeIPBlocked     = 1060
)

// maxReplyBytes membatasi ukuran satu respons generate.
const maxReplyBytes = 32 << 20

// Reply adalah jawaban Gemini untuk satu prompt.
type Reply struct {
	Text   string
	Images []GeneratedImage
	Videos []GeneratedVideo
	// Media: semua link file di bagian lampiran jawaban (gambar, video, musik, sampul). Musik Lyria belum punya
	// posisi pasti di jawaban, jadi pemanggil mencoba link-link ini satu per satu (lihat Session.DownloadAudio)
	Media []string
	// rich: bagian lampiran mentah, untuk dicatat bila hasil yang diminta tidak ditemukan
	rich any

	// Stalled: sambungannya macet sebelum jawabannya lengkap (lihat GenerateImage)
	Stalled bool

	// pengenal percakapan, dibutuhkan untuk mengambil gambar ukuran penuh
	cid, rid, rcid string
}

// GeneratedImage adalah satu gambar buatan Gemini (belum diunduh).
type GeneratedImage struct {
	URL string // preview; ukuran penuh diambil lewat Session.DownloadImage
	ID  string
	Alt string
}

// GeneratedVideo adalah satu video buatan Gemini (Veo), belum diunduh.
type GeneratedVideo struct {
	URL       string
	Thumbnail string
}

// reMediaURL mengenali link file buatan Gemini di bagian lampiran jawaban.
var reMediaURL = regexp.MustCompile(`^https://[^\s"]*(googleusercontent\.com|usercontent\.google\.com|googlevideo\.com)/`)

// placeholder link yang Gemini sisipkan di teks sebagai tempat lampiran
var reArtifact = regexp.MustCompile(`https?://googleusercontent\.com/\S+\s*`)

// Generate mengirim satu prompt sebagai percakapan baru dan menunggu jawabannya
// selesai. Video bisa membuat respons diam beberapa menit, jadi batas waktunya
// diatur pemanggil lewat ctx.
func (s *Session) Generate(ctx context.Context, prompt string) (*Reply, error) {
	return s.GenerateWith(ctx, prompt, nil)
}

// GenerateText seperti Generate untuk jawaban teks: selesai begitu Gemini
// menandai teksnya lengkap. Gemini kadang tidak pernah menutup sambungannya,
// sehingga jawaban yang sudah lengkap ikut tertahan sampai batas waktu.
func (s *Session) GenerateText(ctx context.Context, prompt string) (*Reply, error) {
	return s.start(ctx, prompt, nil, answered)
}

// GenerateWith seperti Generate, dengan lampiran file (mis. foto produk yang
// harus dipakai apa adanya di gambar yang dibuat).
func (s *Session) GenerateWith(ctx context.Context, prompt string, files []File) (*Reply, error) {
	return s.start(ctx, prompt, files, nil)
}

// imageStreamTimeout: Gemini kadang hanya mengirim pembuka jawaban lalu diam, padahal gambarnya tetap dibuat.
// Lewat batas ini sambungannya dilepas dan gambarnya diambil dari percakapannya.
const imageStreamTimeout = 80 * time.Second

// GenerateImage seperti GenerateWith untuk gambar: selesai begitu jawabannya
// lengkap dan gambarnya sudah ada, walau sambungannya masih dibiarkan terbuka.
// Bila sambungannya macet setelah percakapannya terbentuk, hasilnya Stalled:
// ambil gambarnya lewat LatestReply.
func (s *Session) GenerateImage(ctx context.Context, prompt string, files []File) (*Reply, error) {
	streamCtx, cancel := context.WithTimeout(ctx, imageStreamTimeout)
	defer cancel()
	r, err := s.start(streamCtx, prompt, files, pictured)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && r != nil {
		r.Stalled = true
		return r, nil
	}
	return r, err
}

// start mengirim prompt; done (boleh nil) memutuskan kapan respons sudah cukup.
func (s *Session) start(ctx context.Context, prompt string, files []File, done func(body []byte) bool) (*Reply, error) {
	if !s.Ready() {
		if err := s.Init(ctx); err != nil {
			return nil, err
		}
	}
	attached, err := s.uploadAll(ctx, files)
	if err != nil {
		return nil, err
	}
	r, err := s.generate(ctx, prompt, attached, done)
	if !errors.Is(err, ErrAuth) {
		return r, err
	}
	// token bisa kedaluwarsa walau cookie masih berlaku: ambil token baru dan
	// coba sekali lagi sebelum menyimpulkan sesinya mati
	if err := s.Init(ctx); err != nil {
		return nil, err
	}
	return s.generate(ctx, prompt, attached, done)
}

func (s *Session) generate(ctx context.Context, prompt string, attached []any, done func([]byte) bool) (*Reply, error) {
	q, token := s.rpcParams()
	s.mu.Lock()
	lang := s.lang
	s.mu.Unlock()

	id := newUUID()
	req := make([]any, 81)
	var files any // slot lampiran: nil, atau [[[id], nama], ...]
	if len(attached) > 0 {
		files = attached
	}
	req[0] = []any{prompt, 0, nil, files, nil, nil, 0}
	req[1] = []any{lang}
	req[2] = []any{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	req[6] = []any{1}
	req[7] = 1 // streaming
	req[10] = 1
	req[11] = 0
	req[17] = []any{[]any{0}}
	req[18] = 0
	req[27] = 1
	req[30] = []any{4}
	req[41] = []any{1}
	req[53] = 0
	req[59] = id
	req[61] = []any{}
	req[68] = 1
	req[79] = 1
	req[80] = 1
	inner, _ := json.Marshal(req)
	freq, _ := json.Marshal([]any{nil, string(inner)})
	form := url.Values{"at": {token}, "f.req": {string(freq)}}

	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, urlGenerate+"?"+q.Encode(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	s.decorate(hr, map[string]string{
		"Content-Type":              "application/x-www-form-urlencoded;charset=utf-8",
		"Origin":                    "https://gemini.google.com",
		"Referer":                   "https://gemini.google.com/",
		"X-Same-Domain":             "1",
		"x-goog-ext-525005358-jspb": `["` + id + `",1]`,
	})
	resp, err := s.http.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("Gemini tidak dapat dihubungi: %w", err)
	}
	defer resp.Body.Close()
	s.jar.absorb(resp)
	if err := statusError(resp); err != nil {
		if err == ErrAuth {
			s.resetToken()
		}
		return nil, err
	}
	body, err := readStream(io.LimitReader(resp.Body, maxReplyBytes), done)
	if err != nil {
		return partialReply(body, fmt.Errorf("baca jawaban Gemini (%d byte diterima): %w", len(body), err))
	}
	return parseReply(string(body))
}

// partialReply membaca jawaban yang terpotong: kode kesalahan Gemini (mis. limit) didahulukan dari cause, dan
// jawaban yang percakapannya sudah terbentuk ikut dikembalikan bersama cause.
func partialReply(body []byte, cause error) (*Reply, error) {
	r, err := parseReply(string(body))
	if err != nil {
		return nil, err
	}
	if r.cid == "" {
		return nil, cause
	}
	return r, cause
}

// reStreamEnd: envelope "e" menutup setiap respons. Di dalam teks jawaban tanda
// kutipnya selalu di-escape, jadi tidak tertukar.
var reStreamEnd = regexp.MustCompile(`\["e",\d+,[^\[\]"]*\]\]\s*$`)

// lastCandidate adalah keadaan terbaru jawaban di respons yang baru terbaca
// sebagian; complete berarti Gemini sudah menandainya lengkap (status 2).
func lastCandidate(body []byte) (c any, complete bool) {
	envs := frames(string(body))
	for i := len(envs) - 1; i >= 0; i-- {
		if c := at(innerJSON(str(envs[i], 2)), 4, 0); c != nil {
			status, _ := at(c, 8, 0).(float64)
			return c, status == 2
		}
	}
	return nil, false
}

// answered melaporkan apakah teks jawabannya sudah lengkap.
func answered(body []byte) bool {
	c, complete := lastCandidate(body)
	return complete && str(c, 1, 0) != ""
}

// pictured melaporkan apakah jawabannya sudah lengkap dan berisi gambar.
// Jawaban lengkap tanpa gambar tetap ditunggu: gambarnya bisa menyusul.
func pictured(body []byte) bool {
	c, complete := lastCandidate(body)
	if !complete {
		return false
	}
	var r Reply
	fillCandidate(&r, c)
	return len(r.Images) > 0
}

// readStream membaca respons sampai envelope penutup, sampai done (boleh nil)
// menyatakan cukup, atau sampai sambungannya ditutup.
func readStream(r io.Reader, done func([]byte) bool) ([]byte, error) {
	var body []byte
	chunk := make([]byte, 32<<10)
	for {
		n, err := r.Read(chunk)
		body = append(body, chunk[:n]...)
		if errors.Is(err, io.EOF) || reStreamEnd.Match(body[max(0, len(body)-200):]) ||
			n > 0 && done != nil && done(body) {
			return body, nil
		}
		if err != nil {
			return body, err
		}
	}
}

func (s *Session) resetToken() {
	s.mu.Lock()
	s.token = ""
	s.mu.Unlock()
}

// parseReply membaca semua envelope jawaban. Setiap envelope berisi keadaan
// jawaban sejauh itu, jadi yang dipakai adalah nilai terakhir yang terisi.
func parseReply(body string) (*Reply, error) {
	r := &Reply{}
	for _, env := range frames(body) {
		if code, ok := at(env, 5, 2, 0, 1, 0).(float64); ok && code != 0 {
			return nil, replyError(int(code))
		}
		part := innerJSON(str(env, 2))
		if part == nil {
			continue
		}
		if v := str(part, 1, 0); v != "" {
			r.cid = v
		}
		if v := str(part, 1, 1); v != "" {
			r.rid = v
		}
		cands := list(part, 4)
		if len(cands) == 0 {
			continue
		}
		fillCandidate(r, cands[0])
	}
	r.Text = strings.TrimSpace(reArtifact.ReplaceAllString(r.Text, ""))
	return r, nil
}

// fillCandidate membaca teks, gambar, dan video satu kandidat jawaban (bentuk yang sama di stream generate
// maupun di riwayat percakapan).
func fillCandidate(r *Reply, c any) {
	if v := str(c, 0); v != "" {
		r.rcid = v
	}
	if t := str(c, 1, 0); t != "" {
		r.Text = t
	}
	rich := at(c, 12)
	if rich != nil {
		r.rich = rich
		r.Media = mediaURLs(rich, r.Media[:0])
	}
	if imgs := list(field(rich, 7), 0); len(imgs) > 0 {
		r.Images = r.Images[:0]
		for _, g := range imgs {
			if u := str(g, 0, 3, 3); u != "" {
				r.Images = append(r.Images, GeneratedImage{URL: u, ID: str(g, 1, 0), Alt: str(g, 0, 3, 2)})
			}
		}
	}
	if urls := list(field(rich, 59), 0, 0, 0, 0, 7); len(urls) >= 2 {
		u, _ := urls[1].(string)
		th, _ := urls[0].(string)
		if u != "" {
			r.Videos = []GeneratedVideo{{URL: u, Thumbnail: th}}
		}
	}
}

// mediaURLs mengumpulkan link file (unik, urut kemunculan) dari bagian lampiran jawaban.
func mediaURLs(v any, out []string) []string {
	switch t := v.(type) {
	case string:
		if reMediaURL.MatchString(t) {
			for _, u := range out {
				if u == t {
					return out
				}
			}
			out = append(out, t)
		}
	case []any:
		for _, e := range t {
			out = mediaURLs(e, out)
		}
	case map[string]any:
		for _, e := range t {
			out = mediaURLs(e, out)
		}
	}
	return out
}

// RichDump adalah bagian lampiran jawaban dalam JSON (dipotong), untuk log saat hasilnya tidak dikenali.
func (r *Reply) RichDump(limit int) string {
	b, _ := json.Marshal(r.rich)
	if len(b) > limit {
		b = b[:limit]
	}
	return string(b)
}

func replyError(code int) error {
	switch code {
	case codeUsageLimit:
		return ErrUsageLimit
	case codeIPBlocked:
		return ErrBlocked
	case codeTemporary:
		return fmt.Errorf("%w (%d)", ErrTemporary, code)
	case codeModelMismatch, codeModelInvalid:
		return fmt.Errorf("format request ditolak Gemini (%d): protokol mungkin berubah", code)
	default:
		// kode lain di atas 1000 (mis. 1095) menurut Google "masalah tak terduga, coba lagi"
		return fmt.Errorf("%w (%d)", ErrTemporary, code)
	}
}

// newUUID membuat UUID v4 huruf besar seperti yang dikirim web Gemini.
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]))
}
