package llmtool

import (
	"strings"
	"testing"
)

func TestCutResult(t *testing.T) {
	if got := CutResult("pendek", 10); got != "pendek" {
		t.Errorf("hasil pendek berubah: %q", got)
	}
	got := CutResult(strings.Repeat("a", 1000), 100)
	if !strings.HasPrefix(got, strings.Repeat("a", 400)+"\n") || !strings.Contains(got, "BELUM lengkap") {
		t.Errorf("hasil panjang: %q", got)
	}
}
