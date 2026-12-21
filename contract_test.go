package main

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/lumenlanai/kite/pluginsdk/contract"
	"github.com/lumenlanai/kite/pluginsdk/manifest"
)

func TestContract(t *testing.T) {
	contract.Run(t, contract.Options{Root: ".", Calls: []contract.Call{{
		Server: "aliyun", Tool: "get_account", Check: func(t *testing.T, raw json.RawMessage, err error) {
			if err != nil {
				t.Fatal(err)
			}
			var reply toolReply
			if err := json.Unmarshal(raw, &reply); err != nil {
				t.Fatal(err)
			}
			if !reply.IsError || reply.Code() != "ops_permission_denied" {
				t.Fatalf("expected credentials error, got %s", raw)
			}
		},
	}}})

	// The fixture records the 30db0f6 catalog schemas independently of the
	// manifest and the runtime declarations.
	fixture, err := os.ReadFile("testdata/catalog-schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(fixture, &want); err != nil {
		t.Fatal(err)
	}
	plugin, err := newPlugin(nil)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema any    `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	raw := plugin.Handle(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]any)
	for _, tool := range listed.Result.Tools {
		got[tool.Name] = tool.InputSchema
	}
	delete(got, "reconcile")
	if len(got) != len(want) {
		t.Fatalf("catalog tool count = %d, want %d", len(got), len(want))
	}
	for name, schema := range want {
		if !reflect.DeepEqual(got[name], schema) {
			t.Errorf("%s schema = %#v, want %#v", name, got[name], schema)
		}
	}
}

func TestResourceActionManifest(t *testing.T) {
	pluginJSON, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	mcpJSON, err := os.ReadFile("mcp.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse(pluginJSON, mcpJSON)
	if err != nil {
		t.Fatal(err)
	}
	if m.Protocol != "1.1" {
		t.Fatalf("plugin protocol = %q, want 1.1", m.Protocol)
	}
	want := map[string]*manifest.ResourceAction{
		"start_server": {Action: "start", Kinds: []string{"server"}, Arguments: map[string]json.RawMessage{
			"instanceId": json.RawMessage(`"$id"`),
			"region":     json.RawMessage(`"$region"`),
		}},
		"stop_server": {Action: "stop", Kinds: []string{"server"}, Arguments: map[string]json.RawMessage{
			"instanceId": json.RawMessage(`"$id"`),
			"region":     json.RawMessage(`"$region"`),
		}},
		"release_server": {Action: "release", Kinds: []string{"server"}, Arguments: map[string]json.RawMessage{
			"instanceId": json.RawMessage(`"$id"`),
			"region":     json.RawMessage(`"$region"`),
		}},
	}
	got := make(map[string]*manifest.ResourceAction)
	for name, tool := range m.Tools {
		if tool.ResourceAction != nil {
			got[name] = tool.ResourceAction
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected resource actions: %+v", got)
	}

	const badTool = "stop_server"
	tool := m.Tools[badTool]
	tool.ResourceAction.Action = "delete"
	m.Tools[badTool] = tool
	var invalid *manifest.InputError
	if err := m.Validate(); !errors.As(err, &invalid) || invalid.Field != "tools."+badTool+".resourceAction" {
		t.Fatalf("invalid action risk returned %v", err)
	}
}
