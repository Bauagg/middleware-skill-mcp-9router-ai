package llmtool

import "github.com/Bauagg/middleware-skill-ai/internal/pkg/tokens"

const cutNote = "\n[Hasil dipotong, datanya BELUM lengkap. Jangan menghitung total dari sini: " +
	"persempit filter, minta totalnya, atau ambil lebih sedikit kolom.]"

// CutResult memotong hasil tool sampai maxTokens dan memberi tahu model bahwa
// datanya belum lengkap, supaya tidak menyimpulkan dari data sebagian.
func CutResult(text string, maxTokens int) string {
	if cut, ok := tokens.Truncate(text, maxTokens); ok {
		return cut + cutNote
	}
	return text
}
