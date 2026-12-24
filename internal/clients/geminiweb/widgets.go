package geminiweb

import (
	"regexp"
	"strings"
)

// Gemini Web kadang menyisipkan komponen tampilannya sendiri di teks jawaban:
// widget interaktif (<TemplateWidget ... component_placeholder_id="...">, isinya
// JSON) dan saran pertanyaan (<ElicitationsGroup>). Hanya gemini.google.com yang
// bisa menampilkannya; di aplikasi lain keduanya muncul sebagai kode mentah.
const attrs = `(?:"[^"]*"|[^">])*`

var (
	reSuggestions = regexp.MustCompile(`(?s)<ElicitationsGroup\b` + attrs + `>.*?(?:</ElicitationsGroup>|$)`)
	reWidgetOpen  = regexp.MustCompile(`<([A-Z]\w*)\b` + attrs + `component_placeholder_id=` + attrs + `>`)
	reBlankLines  = regexp.MustCompile(`\n{3,}`)
)

// StripWidgets membuang komponen tampilan Gemini dari jawaban. lostContent true
// bila ada widget yang dibuang: isinya bagian dari jawaban, jadi pemanggil
// sebaiknya meminta jawabannya ditulis ulang sebagai teks. Kode biasa (mis. JSX
// yang diminta user) tidak disentuh.
func StripWidgets(text string) (clean string, lostContent bool) {
	text = reSuggestions.ReplaceAllString(text, "")
	for {
		m := reWidgetOpen.FindStringSubmatchIndex(text)
		if m == nil {
			break
		}
		end := m[1]
		if closing := "</" + text[m[2]:m[3]] + ">"; !strings.HasSuffix(text[:end], "/>") {
			if i := strings.Index(text[end:], closing); i >= 0 {
				end += i + len(closing)
			} else {
				end = len(text) // jawaban terpotong di tengah widget
			}
		}
		text, lostContent = text[:m[0]]+text[end:], true
	}
	return strings.TrimSpace(reBlankLines.ReplaceAllString(text, "\n\n")), lostContent
}
