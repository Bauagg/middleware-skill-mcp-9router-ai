package geminiweb

import (
	"context"
	"encoding/json"
	"strings"
)

// rpcListTurns membaca giliran-giliran sebuah percakapan (terbaru lebih dulu).
const rpcListTurns = "hNvQHb"

// Pending melaporkan apakah jawaban hanya pemberitahuan bahwa hasilnya dibuat di belakang layar (video Veo:
// "I'm generating your video... check back"), sehingga hasilnya perlu diambil lagi lewat LatestReply.
func (r *Reply) Pending() bool {
	return len(r.Images) == 0 && len(r.Videos) == 0 && r.cid != ""
}

// LatestReply membaca jawaban terakhir di percakapan yang dimulai Generate (r): gambar/video yang dibuat di
// belakang layar muncul di sini setelah selesai. nil bila percakapannya belum bisa dibaca.
func (s *Session) LatestReply(ctx context.Context, r *Reply) (*Reply, error) {
	payload, _ := json.Marshal([]any{r.cid, 10, nil, 1, []any{1}, []any{4}, nil, 1})
	out, err := s.batch(ctx, rpcListTurns, string(payload))
	if err != nil {
		return nil, err
	}
	turn := list(innerJSON(out), 0)
	if len(turn) == 0 {
		return nil, nil
	}
	cands := list(turn[0], 3, 0)
	if len(cands) == 0 {
		return nil, nil
	}
	latest := &Reply{cid: r.cid, rid: str(turn[0], 0, 1)}
	fillCandidate(latest, cands[0])
	latest.Text = strings.TrimSpace(reArtifact.ReplaceAllString(latest.Text, ""))
	return latest, nil
}
