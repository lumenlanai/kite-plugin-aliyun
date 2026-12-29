package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lumenlanai/kite/pluginsdk/server"
)

type toolReply struct {
	IsError bool            `json:"isError"`
	Content json.RawMessage `json:"structuredContent"`
	Raw     []byte          `json:"-"` // the whole reply, error text included
}

func (r toolReply) Code() string {
	var problem struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.Content, &problem)
	return problem.Code
}

func callTool(t *testing.T, plugin *server.Server, tool, args, callID string, preview json.RawMessage, reconcile any) toolReply {
	t.Helper()
	return callToolContext(t, t.Context(), plugin, tool, args, callID, preview, reconcile)
}

func callToolContext(t *testing.T, ctx context.Context, plugin *server.Server, tool, args, callID string, preview json.RawMessage, reconcile any) toolReply {
	t.Helper()
	if args == "" {
		args = "{}"
	}
	meta := map[string]any{
		server.MetaCallID: callID,
		server.MetaCredentials: map[string]string{
			"access_key_id":     "fixture-id",
			"access_key_secret": "fake",
		},
	}
	if len(preview) > 0 {
		meta[server.MetaPreview] = preview
	}
	if reconcile != nil {
		meta[server.MetaReconcile] = reconcile
	}
	request, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": json.RawMessage(args), "_meta": meta},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := plugin.Handle(ctx, request)
	var response struct {
		Result toolReply       `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Error != nil || response.Result.Content == nil {
		t.Fatalf("invalid MCP response for %s: %s", tool, raw)
	}
	response.Result.Raw = raw
	return response.Result
}

func requireResult(t *testing.T, reply toolReply) json.RawMessage {
	t.Helper()
	if reply.IsError {
		t.Fatalf("tool failed: %s", reply.Content)
	}
	return reply.Content
}

func requireCode(t *testing.T, reply toolReply, code string) {
	t.Helper()
	if !reply.IsError || reply.Code() != code {
		t.Fatalf("expected tool error %s, got %s", code, reply.Content)
	}
}

func contains(t *testing.T, raw json.RawMessage, expected string) {
	t.Helper()
	if !strings.Contains(string(raw), expected) {
		t.Fatalf("missing %q in %s", expected, raw)
	}
}

func newFixturePlugin(t *testing.T, upstream func(*http.Request) (*http.Response, error)) *server.Server {
	t.Helper()
	plugin, err := newPlugin(func(req *http.Request) (*http.Response, error) {
		fixture := httptest.NewRecorder()
		response, err := upstream(req)
		if err != nil {
			t.Error(err)
			return nil, err
		}
		defer response.Body.Close()
		fixture.WriteHeader(response.StatusCode)
		if _, err := io.Copy(fixture, response.Body); err != nil {
			return nil, err
		}
		return fixture.Result(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return plugin
}
