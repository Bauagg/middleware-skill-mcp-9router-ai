package clients

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// Header statis dan header request chat yang diteruskan (forward_headers) sampai ke server MCP;
// header chat lain tidak ikut.
func TestHeaderTransportForwardsDeclaredHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer srv.Close()

	rt := &headerTransport{base: http.DefaultTransport, headers: map[string]string{"X-Api-Key": "k"}, forward: []string{"X-Luma-Context"}}
	chat := http.Header{"X-Luma-Context": {"signed-token"}, "Authorization": {"Bearer user-token"}}
	ctx := userctx.WithRequestHeader(context.Background(), chat)

	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Get("X-Api-Key") != "k" || got.Get("X-Luma-Context") != "signed-token" {
		t.Errorf("headers = %v", got)
	}
	if got.Get("Authorization") != "" {
		t.Error("a chat header not in forward_headers reached the MCP server")
	}

	// tanpa konteks chat (mis. refresh daftar tool di latar belakang): hanya header statis
	req, _ = http.NewRequest(http.MethodPost, srv.URL, nil)
	resp, err = rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Get("X-Luma-Context") != "" || got.Get("X-Api-Key") != "k" {
		t.Errorf("background headers = %v", got)
	}
}
