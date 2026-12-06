package geminiweb

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

// maxUploadBytes membatasi ukuran satu file yang dilampirkan ke prompt.
const maxUploadBytes = 20 << 20

// File adalah lampiran prompt (mis. foto produk yang harus dipakai apa adanya).
type File struct {
	Name string // nama file dengan ekstensi, mis. produk-1.jpg
	MIME string
	Data []byte
}

// upload mengirim satu file ke penyimpanan sementara Gemini dan mengembalikan
// pengenalnya (mis. /contrib_service/ttl_1d/...). Seperti web Gemini, cookie
// tidak ikut: penyimpanan ini di luar domain google.com.
func (s *Session) upload(ctx context.Context, f File) (string, error) {
	if len(f.Data) == 0 {
		return "", fmt.Errorf("lampiran %s kosong", f.Name)
	}
	if len(f.Data) > maxUploadBytes {
		return "", fmt.Errorf("lampiran %s lebih dari %d MB", f.Name, maxUploadBytes>>20)
	}

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, f.Name))
	h.Set("Content-Type", f.MIME)
	part, err := w.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(f.Data); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, urlUpload, &body)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	pushID := s.pushID
	s.mu.Unlock()
	if pushID == "" {
		pushID = defaultPushID
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Origin", "https://gemini.google.com")
	req.Header.Set("Referer", "https://gemini.google.com/")
	req.Header.Set("X-Tenant-Id", "bard-storage")
	req.Header.Set("Push-ID", pushID)

	resp, err := s.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("upload lampiran ke Gemini gagal: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", fmt.Errorf("baca hasil upload Gemini: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("upload lampiran ke Gemini ditolak (status %d)", resp.StatusCode)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return "", fmt.Errorf("upload lampiran ke Gemini tidak mengembalikan pengenal file")
	}
	return id, nil
}

// uploadAll mengunggah semua lampiran dan menyusunnya dalam format pesan
// Gemini: [[[id], nama], ...]. nil bila tanpa lampiran.
func (s *Session) uploadAll(ctx context.Context, files []File) ([]any, error) {
	if len(files) == 0 {
		return nil, nil
	}
	out := make([]any, 0, len(files))
	for _, f := range files {
		id, err := s.upload(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, []any{[]any{id}, f.Name})
	}
	return out, nil
}
