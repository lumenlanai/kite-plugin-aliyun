package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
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
			if !reply.IsError || reply.Code() != "mcp_input_invalid" {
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
	for _, pair := range [][2]string{{"preview_ensure_network", "ensure_network"}, {"preview_stop_server", "stop_server"}} {
		if !reflect.DeepEqual(got[pair[0]], got[pair[1]]) {
			t.Errorf("%s schema = %#v, want the same schema as %s", pair[0], got[pair[0]], pair[1])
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
	if m.Protocol != "1.3" {
		t.Fatalf("plugin protocol = %q, want 1.3", m.Protocol)
	}
	for name, tc := range map[string]struct {
		risk                   string
		confirmWrite, internal bool
		previewTool            string
	}{
		"preview_ensure_network": {"read", false, true, ""},
		"ensure_network":         {"write", true, false, "preview_ensure_network"},
		"preview_stop_server":    {"read", false, true, ""},
		"stop_server":            {"write", false, false, "preview_stop_server"},
	} {
		tool, ok := m.Tools[name]
		if !ok {
			t.Fatalf("manifest is missing tool %s", name)
		}
		if tool.Risk != tc.risk || tool.ConfirmWrite != tc.confirmWrite || tool.Internal != tc.internal || tool.PreviewTool != tc.previewTool {
			t.Fatalf("tool %s = risk %q confirmWrite %v internal %v previewTool %q, want %+v",
				name, tool.Risk, tool.ConfirmWrite, tool.Internal, tool.PreviewTool, tc)
		}
	}
	if preview := m.Tools["preview_ensure_network"]; preview.Label.ZH == "" || preview.Label.EN == "" {
		t.Fatalf("preview_ensure_network label = %+v", preview.Label)
	}
	if preview := m.Tools["preview_stop_server"]; preview.Label.ZH == "" || preview.Label.EN == "" {
		t.Fatalf("preview_stop_server label = %+v", preview.Label)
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

// The fake service refuses the call and echoes the key back. The plugin tells a
// refused key from a missing permission and repeats neither half of the key.
func TestContractCredentialErrors(t *testing.T) {
	for _, tc := range []struct {
		vendor string
		status int
		want   string
	}{
		{"InvalidAccessKeyId.NotFound", 404, "credential_rejected"},
		{"InvalidAccessKeyId.Inactive", 400, "credential_rejected"},
		{"SignatureDoesNotMatch", 400, "credential_rejected"},
		{"NoPermission", 403, "ops_permission_denied"},
		{"InvalidAccessKeyId.AccessPolicyDenied", 403, "ops_permission_denied"},
		{"InvalidTimeStamp.Expired", 400, "ops_upstream_rejected"},
		{"Unlisted", 401, "ops_upstream_rejected"},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			plugin := newFixturePlugin(t, func(*http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{"Code":%q,"Message":"fixture-id fake"}`, tc.vendor)
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			reply := callTool(t, plugin, "get_account", "", "oc_account", nil, nil)
			requireCode(t, reply, tc.want)
			for _, secret := range []string{"fixture-id", "fake"} {
				if strings.Contains(string(reply.Raw), secret) {
					t.Fatalf("reply repeats the key: %s", reply.Raw)
				}
			}
		})
	}
}
