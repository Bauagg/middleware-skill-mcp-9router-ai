package aiaccount

import (
	"errors"
	"net/url"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	gw "github.com/Bauagg/middleware-skill-ai/internal/clients/geminiweb"
)

func TestChatPlain(t *testing.T) {
	const widget = `<TemplateWidget component_placeholder_id="im_1">{"income": 5}</TemplateWidget>`
	cases := []struct {
		name    string
		replies []string // "" = gagal
		want    string
		asked   int
	}{
		{"teks biasa", []string{"Halo."}, "Halo.", 1},
		{"widget ditulis ulang", []string{"Ini:\n" + widget, "| Kas | 5 |"}, "| Kas | 5 |", 2},
		{"tulis ulang gagal", []string{"Ini:\n" + widget, ""}, "Ini:", 2},
		{"tetap widget", []string{"Ini:\n" + widget, widget}, "Ini:", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			got, err := chatPlain([]clients.ChatMessage{{Role: "user", Content: "bagi laba"}}, func(m []clients.ChatMessage) (string, error) {
				asked++
				if m[0].Content != plainTextRule || (asked == 2 && m[len(m)-1].Content != rewriteAsText) {
					t.Fatalf("pesan ke-%d: %+v", asked, m)
				}
				if r := tc.replies[asked-1]; r != "" {
					return r, nil
				}
				return "", errors.New("gagal")
			})
			if err != nil || got != tc.want || asked != tc.asked {
				t.Fatalf("got %q (%v), %d kali", got, err, asked)
			}
		})
	}
}

func TestNoImageError(t *testing.T) {
	cases := []struct {
		name, text string
		want       error // nil: error biasa
	}{
		{"alat gambar tidak ada", "I'm unable to generate that image right now because the image generation tool isn't available in this turn. If you'd like, try again later.", ErrUnsupported},
		{"limit habis", "You've reached your image limit. Try again later.", ErrUsageLimit},
		{"menolak isi", "Saya tidak bisa membuat gambar orang tersebut.", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := noImageError(tc.text)
			for _, kind := range []error{ErrUnsupported, ErrUsageLimit} {
				if errors.Is(err, kind) != (kind == tc.want) {
					t.Errorf("%v: Is(%v) = %v", err, kind, !(kind == tc.want))
				}
			}
		})
	}
}

func TestIsGlitch(t *testing.T) {
	cases := map[string]struct {
		reply gw.Reply
		want  bool
	}{
		"error sementara":     {gw.Reply{Text: "I encountered an error doing what you asked. Could you try again?"}, true},
		"penolakan":           {gw.Reply{Text: "Saya tidak bisa membuat gambar orang itu."}, false},
		"alat tidak tersedia": {gw.Reply{Text: "Something went wrong: image generation tool isn't available"}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := isGlitch(&tc.reply); got != tc.want {
				t.Fatalf("isGlitch = %v, seharusnya %v", got, tc.want)
			}
		})
	}
}

func TestImageSettled(t *testing.T) {
	poll := func(replies ...gw.Reply) int {
		done := imageSettled()
		for i := range replies {
			if done(&replies[i]) {
				return i + 1
			}
		}
		return 0
	}
	text := func(s string) gw.Reply { return gw.Reply{Text: s} }
	picture := gw.Reply{Text: "Ini gambarnya", Images: []gw.GeneratedImage{{URL: "x"}}}
	cases := []struct {
		name    string
		replies []gw.Reply
		want    int // putaran selesai; 0 = masih ditunggu
	}{
		{"gambar langsung ada", []gw.Reply{picture}, 1},
		{"teks pengantar lalu gambar", []gw.Reply{text("Sedang dibuat"), text("Sedang dibuat"), picture}, 3},
		{"alat gambar tidak aktif", []gw.Reply{text(""), text("Maaf, alat gambar saat ini tidak aktif.")}, 2},
		{"teks yang menetap", []gw.Reply{text("a"), text("a"), text("a"), text("a"), text("a")}, 5},
		{"teks masih berubah", []gw.Reply{text("a"), text("ab"), text("abc"), text("abcd"), text("abcde")}, 0},
		{"belum ada jawaban", []gw.Reply{text(""), text(""), text(""), text(""), text(""), text("")}, 0},
	}
	for _, c := range cases {
		if got := poll(c.replies...); got != c.want {
			t.Errorf("%s: selesai di putaran %d, seharusnya %d", c.name, got, c.want)
		}
	}
}

func TestDescribePoll(t *testing.T) {
	cases := []struct {
		latest *gw.Reply
		err    error
		want   string
	}{
		{nil, errors.New("status 400"), "percakapan gagal dibaca: status 400"},
		{nil, &url.Error{Op: "Post", URL: "https://x?f.sid=rahasia", Err: errors.New("terputus")}, "percakapan gagal dibaca: terputus"},
		{nil, nil, "percakapan belum berisi jawaban"},
		{&gw.Reply{}, nil, "jawaban di percakapan masih kosong"},
		{&gw.Reply{Text: "Maaf"}, nil, "jawaban di percakapan: Maaf"},
	}
	for _, c := range cases {
		if got := describePoll(c.latest, c.err); got != c.want {
			t.Errorf("describePoll = %q, seharusnya %q", got, c.want)
		}
	}
}
