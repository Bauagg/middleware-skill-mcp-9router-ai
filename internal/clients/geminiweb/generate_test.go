package geminiweb

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadStream(t *testing.T) {
	stuck := errors.New("sambungan masih terbuka")
	const text = ")]}'\n\n42\n[[\"wrb.fr\",null,\"[\\\"e\\\",4,null]]\"]]\n"
	const end = "25\n[[\"e\",4,null,null,131]]\n"

	open := io.MultiReader(strings.NewReader(text+end), iotest.ErrReader(stuck))
	if got, err := readStream(open); err != nil || string(got) != text+end {
		t.Errorf("jawaban lengkap di sambungan terbuka: %q, %v", got, err)
	}
	if got, err := readStream(io.MultiReader(strings.NewReader(text), iotest.ErrReader(stuck))); !errors.Is(err, stuck) || string(got) != text {
		t.Errorf("jawaban terpotong: %q, %v", got, err)
	}
	if got, err := readStream(iotest.OneByteReader(strings.NewReader(text))); err != nil || string(got) != text {
		t.Errorf("sambungan ditutup tanpa penutup: %q, %v", got, err)
	}
}
