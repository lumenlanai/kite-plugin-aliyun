package aliyun

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/lumenlanai/kite/pluginsdk/server"
)

//go:embed tools.json
var toolsJSON []byte

const reconcileTool = "reconcile"

var reconcileIdentifier = regexp.MustCompile(`^[a-zA-Z0-9-]{1,64}$`)

type toolDefinition struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	Reconcilable bool            `json:"reconcilable"`
}

func New(name, version string, requester Requester) (*server.Server, error) {
	var config struct {
		entry
		Tools []toolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(toolsJSON, &config); err != nil {
		return nil, err
	}
	if requester == nil {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		requester = client.Do
	}
	connector := aliyun{transport{do: requester, entry: config.entry}}
	tools := make([]server.Tool, 0, len(config.Tools))
	reconcilable := make(map[string]bool)
	for _, tool := range config.Tools {
		if tool.Reconcilable {
			reconcilable[tool.Name] = true
		}
		tools = append(tools, server.Tool{
			Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema,
			Call: func(ctx context.Context, call server.Call) (server.Result, error) {
				result, err := connector.invoke(ctx, call, reconcilable)
				if err != nil {
					return server.Result{}, failureCode(err)
				}
				return server.Result{StructuredContent: result}, nil
			},
		})
	}
	return server.New(name, version, tools)
}

type invocationPreview struct {
	LegacySpec   *cloudQuoteSpec `json:"spec"`
	Quote        *OpsServerQuote `json:"serverQuote"`
	HashFields   json.RawMessage `json:"hashFields"`
	ReleaseEIPID string          `json:"releaseEipId"`
	DeleteGroups []string        `json:"deleteGroups"`
}

func (c aliyun) invoke(ctx context.Context, call server.Call, reconcilable map[string]bool) (json.RawMessage, error) {
	var callID string
	if raw := call.Meta[server.MetaCallID]; len(raw) > 0 && json.Unmarshal(raw, &callID) != nil {
		return nil, ErrInput
	}
	var credentials map[string]json.RawMessage
	raw := call.Meta[server.MetaCredentials]
	if len(raw) > 0 && json.Unmarshal(raw, &credentials) != nil {
		return nil, ErrInput
	}
	defer func() {
		for _, field := range credentials {
			clear(field)
		}
	}()
	credential := make(OpsCredential, 2)
	defer credential.Visit(clearCredential)
	for _, key := range []string{"access_key_id", "access_key_secret"} {
		var value string
		if json.Unmarshal(credentials[key], &value) != nil || value == "" {
			return nil, operationCode("ops_permission_denied")
		}
		credential[key] = []byte(value)
	}

	preview := call.Meta[server.MetaPreview]
	if call.Name == reconcileTool {
		raw := call.Meta[server.MetaReconcile]
		if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return json.Marshal(Outcome{Status: "unknown"})
		}
		var original struct {
			CallID    string          `json:"callId"`
			Tool      string          `json:"tool"`
			Status    string          `json:"status"`
			Arguments json.RawMessage `json:"arguments"`
			Preview   json.RawMessage `json:"preview"`
		}
		if json.Unmarshal(raw, &original) != nil || original.CallID == "" ||
			!reconcilable[original.Tool] || callID != "" && callID != original.CallID ||
			original.Status != "unknown" && original.Status != "succeeded" {
			return nil, ErrInput
		}
		if original.Status == "succeeded" && original.Tool != "release_server" {
			return json.Marshal(Outcome{Status: "succeeded"})
		}
		ctx, frozen, err := previewContext(ctx, original.Preview)
		if err != nil {
			return nil, err
		}
		var args struct{ Region, InstanceID string }
		_ = json.Unmarshal(original.Arguments, &args)
		target := ReconcileTarget{Region: args.Region, InstanceID: args.InstanceID}
		switch original.Tool {
		case "create_server":
			if quote := frozen.Quote; quote != nil {
				target.Region = quote.Spec.Region
				target.NeedsEIP = quote.Spec.PublicIP == "eip"
			}
		case "ensure_network":
			target.InstanceID = ""
		case "release_server":
			target.DeleteGroups = frozen.DeleteGroups
			target.ReleaseEIPID = frozen.ReleaseEIPID
		}
		if !reconcileIdentifier.MatchString(target.Region) ||
			original.Tool != "create_server" && original.Tool != "ensure_network" && !reconcileIdentifier.MatchString(target.InstanceID) {
			return json.Marshal(Outcome{Status: "unknown"})
		}
		// Release reconciliation reads the instance before cleaning up its groups
		// for both an unknown operation and a previously successful release.
		outcome, err := c.Reconcile(WithReconcileTarget(ctx, target), &credential, original.Tool, original.CallID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(outcome)
	}

	ctx, frozen, err := previewContext(ctx, preview)
	if err != nil {
		return nil, err
	}
	args := call.Arguments
	if frozen.Quote != nil && (call.Name == "start_server" || call.Name == "preview_start_server") {
		spec := frozen.Quote.Spec
		args, _ = json.Marshal(struct {
			InstanceID string `json:"instanceId"`
			Region     string `json:"region"`
		}{spec.InstanceID, spec.Region})
	}
	if call.Name == "create_server" && frozen.Quote == nil && frozen.LegacySpec == nil {
		return nil, ErrAliyunPreviewStale
	}
	return c.Call(ctx, &credential, call.Name, args, callID)
}

func clearCredential(value []byte) { clear(value) }

func previewContext(ctx context.Context, raw json.RawMessage) (context.Context, invocationPreview, error) {
	var preview invocationPreview
	if len(raw) > 0 && json.Unmarshal(raw, &preview) != nil {
		return ctx, preview, ErrInput
	}
	if quote := preview.Quote; quote != nil {
		ctx = WithAliyunQuote(ctx, quote)
	}
	if fields := preview.HashFields; len(fields) > 0 && !bytes.Equal(fields, []byte("null")) {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(fields))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return ctx, preview, ErrInput
		}
		canonical, err := json.Marshal(value)
		if err != nil {
			return ctx, preview, ErrInput
		}
		ctx = WithAliyunEffect(ctx, canonical)
	}
	return WithReconcileTarget(ctx, ReconcileTarget{ReleaseEIPID: preview.ReleaseEIPID}), preview, nil
}

type operationCode string

func (code operationCode) Code() string  { return string(code) }
func (code operationCode) Error() string { return string(code) }

func failureCode(err error) operationCode {
	var upstream *UpstreamError
	var coded operationCode
	switch {
	case errors.As(err, &coded):
		return coded
	case errors.Is(err, ErrInput), errors.Is(err, ErrUnknownTool):
		return "mcp_input_invalid"
	case errors.Is(err, ErrInstanceMissing):
		return "not_found"
	case errors.Is(err, ErrAliyunPreviewStale):
		return "ops_preview_stale"
	case errors.As(err, &upstream):
		switch upstream.VendorCode {
		case "server_sold_out", "Zone.NotOnSale", "OperationDenied.NoStock", "InsufficientResource", "Insufficient.InstanceCapacity":
			return "server_sold_out"
		case "InsufficientBalance", "InvalidBalance", "Account.Arrearage", "Insufficient.Balance":
			return "server_insufficient_balance"
		case "QuotaExceeded", "QuotaExceeded.Instance", "QuotaExceeded.InstanceType", "QuotaExceeded.MaximumEipInterfaceLimit":
			return "server_quota_exceeded"
		case "AccessDenied", "InvalidAccessKey", "SignatureDoesNotMatch", "OperationDenied.AccountWeakVerified":
			return "ops_permission_denied"
		case "server_billing_unknown", "ops_readback_mismatch":
			return operationCode(upstream.VendorCode)
		case "server_release_blocked", "InvalidOperation.DeletionProtection", "ChargeTypeViolation", "OperationDenied.DeletionProtection",
			"OperationDenied.PrePaid", "InvalidInstance.DeletionProtection", "InvalidInstanceChargeType.NotSupport":
			return "server_release_blocked"
		}
		if upstream.Status == http.StatusForbidden || upstream.Status == http.StatusUnauthorized {
			return "ops_permission_denied"
		}
	}
	return "ops_upstream_rejected"
}
