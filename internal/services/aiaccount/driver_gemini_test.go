package aiaccount

import (
	"errors"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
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
