package proxy

import (
	"encoding/json"
	"strings"
	"unicode"
)

// maxSmallTalkWords membatasi panjang pesan basa-basi.
const maxSmallTalkWords = 8

// Semua kata ditulis tanpa huruf berulang (lihat squeeze): "Hallooo" -> "halo".
var (
	// kata yang menandai sapaan atau ucapan terima kasih
	smallTalkWords = wordSet("halo hai hi hey hei helo asalamualaikum asalamu waalaikumsalam permisi punten tes test ping " +
		"kabar kabarnya makasih makasi terimakasih kasih thanks thank thx trims suwun nuhun bye dadah")
	// waktu: sapaan hanya di awal percakapan ("pagi kak"); di tengah
	// percakapan bisa jadi jawaban atas pertanyaan AI ("pagi atau sore?")
	timeWords = wordSet("pagi siang sore malam")
	// kata pelengkap: tidak menandai apa pun bila berdiri sendiri. "ya" dan
	// "oke" sendirian bisa berarti setuju, jadi bukan basa-basi.
	fillerWords = wordSet("selamat good morning apa gimana bagaimana kak kakak bang mas mbak pak bu bro sis gan min admin ai luma " +
		"ya yah nih dong deh oke ok sip mantap banyak semua semuanya terima you so much alaikum alaikumsalam wr wb kamu")
)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[squeeze(w)] = true
	}
	return set
}

// squeeze membuang huruf berulang berurutan: "hallooo" dan "halo" jadi sama.
func squeeze(s string) string {
	var b strings.Builder
	var prev rune
	for _, r := range s {
		if r != prev {
			b.WriteRune(r)
		}
		prev = r
	}
	return b.String()
}

// isSmallTalk melaporkan apakah pesan user terakhir hanya basa-basi (sapaan,
// terima kasih): cukup dibalas singkat, tanpa skill, catatan, dan tool. Pesan
// yang memuat satu saja kata lain, gambar, atau isi file bukan basa-basi.
func isSmallTalk(messages []map[string]json.RawMessage) bool {
	last, opening := -1, true
	for i := len(messages) - 1; i >= 0; i-- {
		switch role := roleOf(messages[i]); {
		case last < 0 && role == "user":
			last = i
		case last >= 0 && role == "assistant":
			opening = false
		}
	}
	if last < 0 || hasImage(messages[last]["content"]) {
		return false
	}

	words := strings.FieldsFunc(strings.ToLower(contentText(messages[last]["content"])), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) == 0 || len(words) > maxSmallTalkWords {
		return false
	}
	found := false
	for _, w := range words {
		w = squeeze(w)
		switch {
		case smallTalkWords[w]:
			found = true
		case timeWords[w]:
			found = found || opening
		case !fillerWords[w]:
			return false
		}
	}
	return found
}
