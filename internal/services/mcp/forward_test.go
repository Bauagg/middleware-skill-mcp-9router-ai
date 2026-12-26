package mcp

import (
	"context"
	"net/http"
	"testing"

	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

func TestHasForwardHeaders(t *testing.T) {
	luma := ServerConfig{ForwardHeaders: []string{"X-Luma-Context"}}
	with := userctx.WithRequestHeader(context.Background(), http.Header{"X-Luma-Context": {"t"}})
	without := userctx.WithRequestHeader(context.Background(), http.Header{})

	if !hasForwardHeaders(with, luma) {
		t.Error("chat with the header: tools should be offered")
	}
	if hasForwardHeaders(without, luma) || hasForwardHeaders(context.Background(), luma) {
		t.Error("chat without the header: tools must not be offered")
	}
	if !hasForwardHeaders(context.Background(), ServerConfig{}) {
		t.Error("a server asking for no header is always offered")
	}
}

func TestMissingEnv(t *testing.T) {
	t.Setenv("MCP_TEST_SET", "x")
	t.Setenv("MCP_TEST_EMPTY", "")
	got := missingEnv(map[string]string{"A": "${MCP_TEST_SET}", "B": "Bearer ${MCP_TEST_EMPTY}", "C": "static"})
	if len(got) != 1 || got[0] != "MCP_TEST_EMPTY" {
		t.Errorf("missing = %v", got)
	}
}
