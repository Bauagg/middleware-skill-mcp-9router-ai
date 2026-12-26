package geminiweb

import (
	"encoding/json"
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
	if got, err := readStream(open, nil); err != nil || string(got) != text+end {
		t.Errorf("jawaban lengkap di sambungan terbuka: %q, %v", got, err)
	}
	if got, err := readStream(io.MultiReader(strings.NewReader(text), iotest.ErrReader(stuck)), nil); !errors.Is(err, stuck) || string(got) != text {
		t.Errorf("jawaban terpotong: %q, %v", got, err)
	}
	if got, err := readStream(iotest.OneByteReader(strings.NewReader(text)), nil); err != nil || string(got) != text {
		t.Errorf("sambungan ditutup tanpa penutup: %q, %v", got, err)
	}
}

func TestAnswered(t *testing.T) {
	frame := func(text string, status int) string {
		cand := make([]any, 9)
		cand[0], cand[1], cand[8] = "rc_1", []any{text}, []any{status}
		inner, _ := json.Marshal([]any{nil, []any{"c_1", "r_1"}, nil, nil, []any{cand}})
		env, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(inner)}})
		return "9\n" + string(env) + "\n"
	}
	partial, full := ")]}'\n\n"+frame("Ada 4", 1), frame("Ada 4 refund.", 2)
	if answered([]byte(partial)) {
		t.Error("jawaban yang masih ditulis dianggap lengkap")
	}
	if answered([]byte(partial + full[:len(full)/2])) {
		t.Error("frame yang terpotong dianggap lengkap")
	}
	stream := io.MultiReader(strings.NewReader(partial), strings.NewReader(full), iotest.ErrReader(errors.New("sambungan masih terbuka")))
	body, err := readStream(stream, answered)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := parseReply(string(body)); err != nil || r.Text != "Ada 4 refund." {
		t.Errorf("jawaban %+v, %v", r, err)
	}
}

func TestPictured(t *testing.T) {
	frame := func(status int, withImage bool) string {
		cand := make([]any, 13)
		cand[0], cand[1], cand[8] = "rc_1", []any{"Ini gambarnya."}, []any{status}
		if withImage {
			rich := make([]any, 8)
			rich[7] = []any{[]any{[]any{[]any{nil, nil, nil, []any{nil, nil, "poster", "https://lh3.googleusercontent.com/a"}}, []any{"img_1"}}}}
			cand[12] = rich
		}
		inner, _ := json.Marshal([]any{nil, []any{"c_1", "r_1"}, nil, nil, []any{cand}})
		env, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(inner)}})
		return "9\n" + string(env) + "\n"
	}
	if pictured([]byte(frame(1, true))) {
		t.Error("gambar yang belum final dianggap selesai")
	}
	if pictured([]byte(frame(2, false))) {
		t.Error("jawaban tanpa gambar dianggap selesai")
	}
	stream := io.MultiReader(strings.NewReader(frame(1, false)), strings.NewReader(frame(2, true)), iotest.ErrReader(errors.New("sambungan masih terbuka")))
	body, err := readStream(stream, pictured)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := parseReply(string(body)); err != nil || len(r.Images) != 1 {
		t.Errorf("jawaban %+v, %v", r, err)
	}
}

func TestPartialReply(t *testing.T) {
	cause := errors.New("sambungan macet")
	env := func(e ...any) []byte {
		b, _ := json.Marshal([]any{e})
		return append([]byte("9\n"), b...)
	}
	opening := env("wrb.fr", nil, `[null,["c_1","r_1"]]`)
	if r, err := partialReply(opening, cause); !errors.Is(err, cause) || r == nil || !r.Pending() {
		t.Errorf("percakapan yang sudah terbentuk: %+v, %v", r, err)
	}
	if r, err := partialReply([]byte(")]}'\n"), cause); !errors.Is(err, cause) || r != nil {
		t.Errorf("belum ada percakapan: %+v, %v", r, err)
	}
	limit := env("wrb.fr", nil, nil, nil, nil, []any{8, nil, []any{[]any{nil, []any{codeUsageLimit}}}})
	if _, err := partialReply(limit, cause); !errors.Is(err, ErrUsageLimit) {
		t.Errorf("kode limit seharusnya terbaca, dapat %v", err)
	}
}
