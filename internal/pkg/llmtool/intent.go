package llmtool

import (
	"strings"
	"unicode"
)

// Intent mengenali pesan yang meminta sesuatu (mis. gambar) dari kata-kata
// di dalamnya. User mengetik cepat dan sering salah ketik ("ambar", "gmbr",
// "vidio"), jadi selain kata persis dan awalan, kata panjang yang berbeda satu
// huruf dari kata kunci juga dikenali.
type Intent struct {
	Words    []string // kata persis
	Prefixes []string // awalan (mis. "gambar" untuk "gambarkan")
	// Fuzzy: kata kunci (minimal 5 huruf) yang tetap dikenali bila salah ketik satu huruf
	Fuzzy []string
}

// Match melaporkan apakah teks memuat salah satu kata kunci.
func (in Intent) Match(text string) bool {
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		for _, k := range in.Words {
			if w == k {
				return true
			}
		}
		for _, p := range in.Prefixes {
			if strings.HasPrefix(w, p) {
				return true
			}
		}
		if len([]rune(w)) < 4 {
			continue
		}
		for _, k := range in.Fuzzy {
			if oneEdit(w, k) || (len(w) > len(k) && oneEdit(w[:len(k)], k)) {
				return true
			}
		}
	}
	return false
}

// oneEdit melaporkan apakah a dan b sama atau berbeda tepat satu huruf
// (sisip, hapus, ganti, atau dua huruf bersebelahan tertukar).
func oneEdit(a, b string) bool {
	ra, rb := []rune(a), []rune(b)
	if len(ra) > len(rb) {
		ra, rb = rb, ra
	}
	switch len(rb) - len(ra) {
	case 0:
		diff := -1
		for i := range ra {
			if ra[i] != rb[i] {
				if diff >= 0 {
					// tertukar: "gamabr" -> "gambar"
					return diff == i-1 && ra[diff] == rb[i] && ra[i] == rb[diff] && string(ra[i+1:]) == string(rb[i+1:])
				}
				diff = i
			}
		}
		return true
	case 1:
		i := 0
		for i < len(ra) && ra[i] == rb[i] {
			i++
		}
		return string(ra[i:]) == string(rb[i+1:])
	}
	return false
}
