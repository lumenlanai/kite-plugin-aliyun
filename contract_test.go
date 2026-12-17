package main

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/lumenlanai/kite/pluginsdk/contract"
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
