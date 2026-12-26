package aiaccount

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	gw "github.com/Bauagg/middleware-skill-ai/internal/clients/geminiweb"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
)

// geminiDriver memakai Gemini Web (gemini.google.com) dengan sesi login Google.
type geminiDriver struct{}

func (geminiDriver) Info() DriverInfo {
	return DriverInfo{
		Key:         "gemini",
		Name:        "Gemini",
		Description: "Akun Google dengan Gemini (mis. Google AI Plus/Pro): chat (cadangan saat 9Router habis), gambar, video Veo, dan musik Lyria memakai kuota langganan akun.",
		Auth:        AuthBrowser,
		Text:        true,
		Image:       true,
		Video:       true,
		Music:       true,

		LoginURL:       "https://accounts.google.com/ServiceLogin?continue=https%3A%2F%2Fgemini.google.com%2Fapp",
		CookieDomains:  []string{"google.com"},
		SessionCookies: []string{"__Secure-1PSID"},
		Builtin:        true,
	}
}

func (geminiDriver) Open(_ *Provider, secret map[string]string) Session {
	return &geminiSession{s: gw.NewSession(secret)}
}

type geminiSession struct{ s *gw.Session }

// Jawaban Gemini tanpa gambar/video yang berarti limitnya habis.
var reLimit = regexp.MustCompile(`(?i)limit|quota|try again (later|in|after)|reached|batas|kuota|coba lagi (nanti|dalam)`)

// Jawaban Gemini saat akun ini sedang tidak diberi alat gambar, padahal limitnya
// belum tentu habis: akun lain bisa saja punya.
var reNoImageTool = regexp.MustCompile(`(?i)image generation (tool|feature|capability)?\s*(is|are)?\s*(not|n't|isn't) available|tool isn't available|unable to generate (that|this|the) image right now|(alat|fitur) (pembuat(an)? )?gambar.{0,30}(tidak|belum) (tersedia|aktif)`)

// Jawaban Gemini yang berarti error sementara (bukan penolakan).
var reGlitch = regexp.MustCompile(`(?i)encountered an error|something went wrong|terjadi (kesalahan|error)`)

func (g *geminiSession) Check(ctx context.Context) error {
	err := g.s.Init(ctx)
	if err == nil {
		err = g.s.Rotate(ctx)
	}
	return geminiErr(err)
}

func (g *geminiSession) Email() string { return g.s.Email() }

func (g *geminiSession) Refresh(ctx context.Context) error { return geminiErr(g.s.Refresh(ctx)) }

func (g *geminiSession) Secret() (map[string]string, bool) { return g.s.Cookies() }

// Chat mengirim seluruh percakapan sebagai satu pesan: Gemini Web tidak
// mengenal pesan system dan riwayat dari luar, jadi keduanya ditulis sebagai teks.
func (g *geminiSession) Chat(ctx context.Context, messages []clients.ChatMessage) (string, error) {
	return chatPlain(messages, func(m []clients.ChatMessage) (string, error) {
		r, err := g.s.GenerateText(ctx, transcript(m, maxPromptRunes))
		if err != nil {
			return "", geminiErr(err)
		}
		return strings.TrimSpace(r.Text), nil
	})
}

// plainTextRule menahan komponen tampilan yang hanya dikenal gemini.google.com,
// dan data pribadi pemilik akun (Drive, Gmail): yang membaca jawaban ini bisa
// orang lain di usaha yang sama.
const plainTextRule = "Jawab dengan teks dan markdown biasa (tabel boleh). Jangan memakai widget, simulasi interaktif, atau tag seperti <TemplateWidget> dan <Elicitation>. " +
	"Jangan memakai, mencari, atau menyebut isi Google Drive, Gmail, Kalender, atau riwayat pribadi pemilik akun ini. Pakai hanya isi percakapan ini dan tool yang disebut di dalamnya."

const rewriteAsText = "Tulis ulang jawabanmu di atas sebagai teks dan tabel markdown biasa, dengan angka yang sama. Ganti isi widget-nya dengan tabel. Langsung jawabannya saja, tanpa menyebut penulisan ulang ini."

// chatPlain meminta jawaban dan memastikan hasilnya teks biasa. Bila Gemini
// tetap memakai widget, jawabannya diminta ditulis ulang satu kali, karena
// angka di dalam widget ikut hilang kalau hanya dibuang.
func chatPlain(messages []clients.ChatMessage, ask func([]clients.ChatMessage) (string, error)) (string, error) {
	messages = append([]clients.ChatMessage{{Role: "system", Content: plainTextRule}}, messages...)
	raw, err := ask(messages)
	if err != nil {
		return "", err
	}
	text, lostContent := gw.StripWidgets(raw)
	if lostContent {
		again, err := ask(append(messages,
			clients.ChatMessage{Role: "assistant", Content: raw},
			clients.ChatMessage{Role: "user", Content: rewriteAsText}))
		if err != nil {
			logger.Warn("jawaban Gemini berisi widget dan gagal ditulis ulang", zap.Error(err))
		} else if rewritten, _ := gw.StripWidgets(again); rewritten != "" {
			text = rewritten
		}
	}
	if text == "" {
		return "", errors.New("Gemini tidak menjawab")
	}
	return text, nil
}

func (g *geminiSession) Image(ctx context.Context, prompt, size string) (*clients.GeneratedImage, error) {
	return g.ImageWith(ctx, prompt, size, nil)
}

// ImageWith membuat gambar dengan gambar bahan terlampir (diunggah seperti
// lampiran di web Gemini), mis. foto produk yang harus dipakai apa adanya.
func (g *geminiSession) ImageWith(ctx context.Context, prompt, _ string, inputs []clients.InputImage) (*clients.GeneratedImage, error) {
	files := make([]gw.File, 0, len(inputs))
	for i, in := range inputs {
		files = append(files, gw.File{Name: fmt.Sprintf("bahan-%d%s", i+1, extFor(in.MIME)), MIME: in.MIME, Data: in.Data})
	}
	instruction := "Generate an image: "
	if len(files) > 0 {
		instruction = "Generate an image using the attached images as instructed: "
	}
	r, err := g.askImage(ctx, instruction+prompt, files)
	if err == nil && isGlitch(r) {
		// error sesaat biasanya hilang bila diminta sekali lagi, seperti saran Gemini sendiri
		logger.Warn("Gemini error sementara saat membuat gambar, dicoba sekali lagi", zap.String("jawaban", clip(r.Text, 200)))
		r, err = g.askImage(ctx, instruction+prompt, files)
	}
	if err != nil {
		return nil, err
	}
	if len(r.Images) == 0 {
		return nil, noImageError(r.Text)
	}
	data, err := g.s.DownloadImage(ctx, r, r.Images[0])
	if err != nil {
		return nil, geminiErr(err)
	}
	return &clients.GeneratedImage{Data: data, MIME: http.DetectContentType(data)}, nil
}

// askImage meminta gambar sekali; bila sambungannya macet, hasilnya diambil dari percakapannya.
func (g *geminiSession) askImage(ctx context.Context, prompt string, files []gw.File) (*gw.Reply, error) {
	r, err := g.s.GenerateImage(ctx, prompt, files)
	if err != nil {
		return nil, geminiErr(err)
	}
	if r.Stalled && r.Pending() {
		if r, err = g.awaitReply(ctx, r, imageSettled()); err != nil {
			return nil, fmt.Errorf("sambungan Gemini macet dan gambarnya belum ada di percakapannya: %w", geminiErr(err))
		}
	}
	return r, nil
}

// textOnlyPolls: berapa kali berturut-turut percakapannya berisi teks yang sama tanpa gambar sebelum teks itu
// dianggap jawaban akhir (sekitar satu menit). Teks pengantar bisa muncul lebih dulu daripada gambarnya.
const textOnlyPolls = 5

// imageSettled memutuskan kapan percakapan gambar selesai dibaca: gambarnya ada, Gemini bilang alat gambarnya tidak
// tersedia, atau jawabannya tetap teks saja. Tanpa ini penolakan berupa teks ditunggu sampai batas waktu habis.
func imageSettled() func(*gw.Reply) bool {
	text, same := "", 0
	return func(latest *gw.Reply) bool {
		if len(latest.Images) > 0 || reNoImageTool.MatchString(latest.Text) {
			return true
		}
		if latest.Text == "" || latest.Text != text {
			text, same = latest.Text, 1
			return false
		}
		same++
		return same >= textOnlyPolls
	}
}

// isGlitch menandai jawaban tanpa gambar yang hanya berisi error sementara, bukan limit atau penolakan.
func isGlitch(r *gw.Reply) bool {
	return len(r.Images) == 0 && reGlitch.MatchString(r.Text) && !reLimit.MatchString(r.Text) && !reNoImageTool.MatchString(r.Text)
}

// noImageError menerjemahkan jawaban teks Gemini atas permintaan gambar.
func noImageError(text string) error {
	switch {
	case reNoImageTool.MatchString(text):
		return classify(ErrUnsupported, errors.New("akun ini sedang tidak bisa membuat gambar di Gemini"))
	case reLimit.MatchString(text):
		return classify(ErrUsageLimit, fmt.Errorf("limit gambar Gemini habis: %s", clip(text, 200)))
	}
	return fmt.Errorf("Gemini tidak membuat gambar: %s", clip(text, 300))
}

func (g *geminiSession) Video(ctx context.Context, prompt string) ([]byte, error) {
	return g.VideoWith(ctx, prompt, nil)
}

// VideoWith membuat video (Veo) dengan gambar bahan terlampir, mis. foto produk yang harus tampil apa adanya.
func (g *geminiSession) VideoWith(ctx context.Context, prompt string, inputs []clients.InputImage) ([]byte, error) {
	files := make([]gw.File, 0, len(inputs))
	for i, in := range inputs {
		files = append(files, gw.File{Name: fmt.Sprintf("bahan-%d%s", i+1, extFor(in.MIME)), MIME: in.MIME, Data: in.Data})
	}
	instruction := "Create a video (not an image): "
	if len(files) > 0 {
		instruction = "Create a video (not an image) using the attached images as instructed: "
	}
	r, err := g.s.GenerateWith(ctx, instruction+prompt, files)
	if err != nil {
		return nil, geminiErr(err)
	}
	// Veo bekerja di belakang layar: jawaban pertama hanya "sedang membuat video", hasilnya diambil
	// dari percakapan itu sampai muncul (batas waktunya dari ctx, lihat videoTimeout)
	if r.Pending() && !reLimit.MatchString(r.Text) {
		if done, err := g.awaitVideo(ctx, r); err == nil {
			r = done
		} else if ctx.Err() != nil {
			return nil, fmt.Errorf("Gemini belum selesai membuat video dalam batas waktu")
		}
	}
	switch {
	case len(r.Videos) > 0:
	case len(r.Images) > 0, reLimit.MatchString(r.Text):
		// gambar sebagai ganti video = limit video harian habis
		return nil, classify(ErrUsageLimit, errors.New("limit video Gemini habis"))
	case reGlitch.MatchString(r.Text):
		return nil, fmt.Errorf("Gemini sedang error sementara: %s", clip(r.Text, 200))
	default:
		return nil, fmt.Errorf("Gemini tidak membuat video: %s", clip(r.Text, 300))
	}
	data, err := g.s.DownloadVideo(ctx, r.Videos[0])
	return data, geminiErr(err)
}

// videoPoll adalah jeda membaca ulang percakapan selama video dibuat di belakang layar.
const videoPoll = 15 * time.Second

// awaitVideo membaca ulang percakapan sampai videonya muncul, atau Gemini menjawab limit habis.
func (g *geminiSession) awaitVideo(ctx context.Context, r *gw.Reply) (*gw.Reply, error) {
	return g.awaitReply(ctx, r, func(latest *gw.Reply) bool { return len(latest.Videos) > 0 })
}

// awaitReply membaca ulang percakapan sampai ready terpenuhi, atau Gemini menjawab limit habis. Bila waktunya habis,
// error-nya memuat isi terakhir percakapan: tanpa itu "tidak terbaca" dan "Gemini diam" tidak bisa dibedakan.
func (g *geminiSession) awaitReply(ctx context.Context, r *gw.Reply, ready func(*gw.Reply) bool) (*gw.Reply, error) {
	last := "belum sempat dibaca"
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (%s)", ctx.Err(), last)
		case <-time.After(videoPoll):
		}
		latest, err := g.s.LatestReply(ctx, r)
		if ctx.Err() == nil {
			last = describePoll(latest, err)
		}
		if err != nil {
			if errors.Is(err, gw.ErrAuth) || errors.Is(err, gw.ErrBlocked) {
				return nil, err
			}
			continue // gangguan sesaat: coba lagi di putaran berikutnya
		}
		if latest == nil {
			continue
		}
		if ready(latest) || reLimit.MatchString(latest.Text) {
			return latest, nil
		}
	}
}

// describePoll meringkas satu kali baca percakapan untuk pesan error.
func describePoll(latest *gw.Reply, err error) string {
	switch {
	case err != nil:
		// alamatnya memuat pengenal sesi Google, jadi hanya sebabnya yang ditulis
		if u := (*url.Error)(nil); errors.As(err, &u) {
			err = u.Err
		}
		return "percakapan gagal dibaca: " + clip(err.Error(), 200)
	case latest == nil:
		return "percakapan belum berisi jawaban"
	case latest.Text == "":
		return "jawaban di percakapan masih kosong"
	}
	return "jawaban di percakapan: " + clip(latest.Text, 200)
}

// Music membuat satu musik instrumental (Lyria). Hasilnya file audio, atau video MP4 bila Gemini memberi musiknya
// gambar sampul; tipenya ikut dikembalikan.
func (g *geminiSession) Music(ctx context.Context, prompt string) ([]byte, string, error) {
	r, err := g.s.Generate(ctx, "Create a music track: instrumental only, no vocals, no lyrics. Do not ask questions, create it right away. "+prompt)
	if err != nil {
		return nil, "", geminiErr(err)
	}
	// seperti video, musik bisa dibuat di belakang layar: percakapannya dibaca ulang sampai lampirannya muncul
	if len(r.Media) == 0 && r.Pending() && !reLimit.MatchString(r.Text) {
		if done, err := g.awaitReply(ctx, r, func(latest *gw.Reply) bool { return len(latest.Media) > 0 }); err == nil {
			r = done
		} else if ctx.Err() != nil {
			return nil, "", fmt.Errorf("Gemini belum selesai membuat musik dalam batas waktu")
		}
	}
	switch {
	case len(r.Media) > 0:
	case reLimit.MatchString(r.Text):
		return nil, "", classify(ErrUsageLimit, errors.New("limit musik Gemini habis"))
	case reGlitch.MatchString(r.Text):
		return nil, "", fmt.Errorf("Gemini sedang error sementara: %s", clip(r.Text, 200))
	default:
		return nil, "", fmt.Errorf("Gemini tidak membuat musik: %s", clip(r.Text, 300))
	}
	data, ctype, err := g.s.DownloadAudio(ctx, r)
	if err != nil {
		// letak file musik di jawaban Gemini belum pasti: bagian lampirannya dicatat untuk diperiksa
		logger.Warn("musik Gemini tidak bisa diunduh", zap.Strings("media", r.Media), zap.String("rich", r.RichDump(4000)), zap.Error(err))
		return nil, "", geminiErr(err)
	}
	return data, ctype, nil
}

// extFor memberi ekstensi nama lampiran dari tipe gambarnya.
func extFor(mime string) string {
	switch mime {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	}
	return ".jpg"
}

// geminiErr menerjemahkan kesalahan klien Gemini ke kesalahan Service.
func geminiErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gw.ErrAuth):
		return classify(ErrAuth, errors.New("sesi Google tidak berlaku: login ulang"))
	case errors.Is(err, gw.ErrUsageLimit):
		return classify(ErrUsageLimit, err)
	case errors.Is(err, gw.ErrBlocked):
		return classify(ErrBlocked, err)
	case errors.Is(err, gw.ErrTemporary):
		return classify(ErrTemporary, err)
	}
	return err
}
