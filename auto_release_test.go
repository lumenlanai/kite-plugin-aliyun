package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A server with a release time, against a fake Alibaba Cloud: the time is sent
// on unchanged, the receipt names what was created, and a failure says
// notCreated only when no server can exist.
func TestAliyunAutoRelease(t *testing.T) {
	var runStatus, requests int
	var runBody, sentTime string
	var runErr error
	var noDisks, readFails, released, dataImage, diskFails, eipBound, pending bool
	var emptyReads, deletes int
	var deleteStatus int
	var unlistedOwner string
	var override map[string]string // action to the reply that replaces the fixture's
	bandwidth, deleteBody := `{"TradePrice":0.5,"Currency":"CNY"}`, ""
	regular, diskPrice := "0.2362", "0.029"
	plugin, err := newPlugin(func(req *http.Request) (*http.Response, error) {
		requests++
		reply := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Date": {"Wed, 02 Jan 2030 00:00:00 GMT"}},
				Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		args := req.PostForm
		if body := override[args.Get("Action")]; body != "" {
			if strings.Contains(body, `"Code"`) {
				return reply(500, body)
			}
			return reply(200, body)
		}
		switch args.Get("Action") {
		case "DescribeSpotAdvice":
			return reply(200, `{"AvailableSpotZones":{"AvailableSpotZone":[{"ZoneId":"us-west-1a","AvailableSpotResources":{"AvailableSpotResource":[{"InstanceType":"ecs.fixture","InterruptionRate":1}]}}]}}`)
		case "DescribePrice":
			if args.Get("ResourceType") == "bandwidth" {
				return reply(200, `{"PriceInfo":{"Price":`+bandwidth+`}}`)
			}
			compute := regular
			if args.Get("SpotStrategy") != "" {
				compute = "0.0213"
			}
			return reply(200, `{"PriceInfo":{"Price":{"TradePrice":0.05,"Currency":"CNY","DetailInfos":{"DetailInfo":[{"Resource":"instanceType","TradePrice":`+compute+`},{"Resource":"systemDisk","TradePrice":`+diskPrice+`}]}}}}`)
		case "DescribeImages":
			mappings := `{"Type":"system"}`
			if dataImage {
				mappings += `,{"Type":"data"}`
			}
			if unlistedOwner != "" {
				mappings = ""
			}
			return reply(200, `{"Images":{"Image":[{"ImageId":"ubuntu","ImageOwnerAlias":"`+unlistedOwner+`","DiskDeviceMappings":{"DiskDeviceMapping":[`+mappings+`]}}]}}`)
		case "GetPayAsYouGoPrice":
			return reply(200, `{"Success":true,"Data":{"Currency":"CNY","ModuleDetails":{"ModuleDetail":[{"ModuleCode":"`+args.Get("ModuleList.1.ModuleCode")+`","CostAfterDiscount":0.5}]}}}`)
		case "DescribeEipAddresses":
			if eipBound {
				return reply(200, `{"TotalCount":1,"EipAddresses":{"EipAddress":[{"AllocationId":"eip-1","IpAddress":"203.0.113.5","Status":"InUse","InstanceId":"i-1","InstanceType":"EcsInstance"}]}}`)
			}
			return reply(200, `{"TotalCount":0,"EipAddresses":{"EipAddress":[]}}`)
		case "AllocateEipAddress":
			return reply(200, `{"AllocationId":"eip-1","EipAddress":"203.0.113.5"}`)
		case "AssociateEipAddress":
			return reply(500, `{"Code":"InternalError"}`)
		case "DeleteInstances":
			deletes++
			if args.Get("RegionId") != "us-west-1" {
				return nil, fmt.Errorf("release left the previewed region")
			}
			return reply(deleteStatus, deleteBody)
		case "DescribeVSwitches":
			return reply(200, `{"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-1","VpcId":"vpc-1","ZoneId":"us-west-1a"}]}}`)
		case "DescribeSecurityGroups":
			if args.Get("Tag.1.Key") == "kite-call" || args.Get("SecurityGroupId") != "" {
				return reply(200, `{"SecurityGroups":{"SecurityGroup":[{"SecurityGroupId":"sg-1","Tags":{"Tag":[{"TagKey":"kite-managed","TagValue":"1"},{"TagKey":"kite-call","TagValue":"oc_auto"}]}}]}}`)
			}
			return reply(200, `{"SecurityGroups":{"SecurityGroup":[]}}`)
		case "CreateSecurityGroup":
			return reply(200, `{"SecurityGroupId":"sg-1"}`)
		case "AuthorizeSecurityGroup", "DeleteSecurityGroup", "DescribeNetworkInterfaces":
			return reply(200, `{}`)
		case "RunInstances":
			if args.Get("DryRun") == "true" {
				return reply(400, `{"Code":"DryRunOperation"}`)
			}
			sentTime = args.Get("AutoReleaseTime")
			if runErr != nil {
				return nil, runErr
			}
			return reply(runStatus, runBody)
		case "DescribeInstances":
			if readFails {
				return reply(500, `{"Code":"InternalError"}`)
			}
			if args.Get("InstanceIds") != "" && emptyReads > 0 {
				emptyReads--
				return reply(200, `{"Instances":{"Instance":[]}}`)
			}
			if released {
				return reply(200, `{"Instances":{"Instance":[]}}`)
			}
			status := "Running"
			if pending {
				status = "Pending"
			}
			return reply(200, `{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-1","Status":"`+status+`","AutoReleaseTime":"2030-01-02T03:04Z","PublicIpAddress":{"IpAddress":["203.0.113.7"]},"EipAddress":{"AllocationId":"eip-user","IpAddress":"203.0.113.99"},"SecurityGroupIds":{"SecurityGroupId":["sg-1"]},"Tags":{"Tag":[{"TagKey":"kite-call","TagValue":"oc_auto"}]}}]}}`)
		case "DescribeDisks":
			if diskFails {
				return reply(500, `{"Code":"InternalError"}`)
			}
			if noDisks {
				return reply(200, `{"Disks":{"Disk":[]}}`)
			}
			return reply(200, `{"Disks":{"Disk":[{"DiskId":"d-1","Type":"system","DeleteWithInstance":true,"DeleteAutoSnapshot":true},{"DiskId":"d-user","Type":"data"}]}}`)
		case "DescribeSnapshots":
			return reply(200, `{"Snapshots":{"Snapshot":[{"SnapshotId":"s-auto","SnapshotType":"auto"},{"SnapshotId":"s-user","SnapshotType":"user"}]}}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", args.Get("Action"))
	})
	if err != nil {
		t.Fatal(err)
	}
	const base = `{"region":"us-west-1","zone":"us-west-1a","instanceType":"ecs.fixture","image":"ubuntu","diskGiB":40,"bandwidthMbps":3,"sshCidrs":["203.0.113.10/32"],"spot":{"strategy":"SpotWithPriceLimit","priceLimit":0.05,"durationHours":0,"interruption":"Terminate"}`
	// The seconds are not zero so that any rewriting of the time would show.
	const args = base + `,"autoReleaseAt":"2030-01-02T03:04:59Z"}`
	quote := requireResult(t, callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil))
	contains(t, quote, `"maxPerHour":{"amountMinor":5,"currency":"CNY"},"traffic":{"unitPerGB":{"amountMinor":50,"currency":"CNY"},"bandwidthMbps":3},"vendorTime":"2030-01-02T00:00:00Z"`)

	requests = 0
	for _, value := range []string{`null`, `""`, `"tomorrow"`} {
		reply := callTool(t, plugin, "create_server", base+`,"autoReleaseAt":`+value+`}`, "oc_auto", quote, nil)
		requireCode(t, reply, "mcp_input_invalid")
		contains(t, reply.Content, `"notCreated":true`)
	}
	if requests != 0 {
		t.Fatalf("an unusable release time reached Alibaba Cloud %d times", requests)
	}

	const ran = `{"InstanceIdSets":{"InstanceIdSet":["i-1"]}}`
	for _, tc := range []struct {
		name, body, code           string
		status                     int
		err                        error
		readFails, noDisks, absent bool // absent: no server can exist
		known                      string
	}{
		{name: "refused", status: 400, body: `{"Code":"InvalidAutoReleaseTime.Malformed"}`, code: "ops_upstream_rejected", absent: true},
		{name: "same token still running", status: 409, body: `{"Code":"IdempotentProcessing"}`, code: "ops_outcome_unknown"},
		{name: "disconnected", err: io.ErrUnexpectedEOF, code: "ops_outcome_unknown"},
		{name: "timed out", err: context.DeadlineExceeded, code: "ops_outcome_unknown"},
		{name: "unreadable reply", status: 200, body: `{"InstanceIdSets":`, code: "ops_outcome_unknown"},
		{name: "readback failed", status: 200, body: ran, readFails: true, code: "ops_outcome_unknown", known: `"created":[{"kind":"server","id":"i-1"},{"kind":"security_group","id":"sg-1"}]`},
		{name: "disks not visible", status: 200, body: ran, noDisks: true, code: "ops_outcome_unknown", known: `{"kind":"security_group","id":"sg-1"},{"kind":"ip","id":"203.0.113.7"}]`},
	} {
		runStatus, runBody, runErr, readFails, noDisks = tc.status, tc.body, tc.err, tc.readFails, tc.noDisks
		reply := callTool(t, plugin, "create_server", args, "oc_auto", quote, nil)
		if reply.Code() != tc.code || strings.Contains(string(reply.Content), `"notCreated":true`) != tc.absent ||
			!strings.Contains(string(reply.Content), tc.known) {
			t.Errorf("%s: %s", tc.name, reply.Content)
		}
	}

	runStatus, runBody, runErr, readFails, noDisks = 200, ran, nil, false, false
	receipt := requireResult(t, callTool(t, plugin, "create_server", args, "oc_auto", quote, nil))
	// The data disk and elastic IP on the server were not made by this call.
	const created = `"created":[{"kind":"server","id":"i-1"},{"kind":"security_group","id":"sg-1"},{"kind":"disk","id":"d-1"},{"kind":"ip","id":"203.0.113.7"}]`
	for _, want := range []string{created, `"publicIpAddress":"203.0.113.7"`, `"releaseAt":"2030-01-02T03:04:00Z"`} {
		contains(t, receipt, want)
	}
	if sentTime != "2030-01-02T03:04:59Z" {
		t.Fatalf("AutoReleaseTime = %q", sentTime)
	}

	original := map[string]any{"callId": "oc_auto", "tool": "create_server", "status": "unknown", "preview": quote,
		"arguments": map[string]any{"region": "us-west-1", "autoReleaseAt": "2030-01-02T03:04:59Z"}}
	for _, missing := range []bool{true, false} {
		noDisks = missing
		outcome := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_auto", nil, original))
		if missing {
			contains(t, outcome, `"status":"unknown"`)
			contains(t, outcome, `"instanceId":"i-1"`)
			continue
		}
		for _, want := range []string{`"status":"succeeded"`, created, `"releaseAt":"2030-01-02T03:04:00Z"`} {
			contains(t, outcome, want)
		}
	}

	// A known elastic IP survives every later failure, here and when reconciling.
	eipArgs := strings.Replace(args, `"diskGiB"`, `"publicIp":"eip","diskGiB"`, 1)
	eipQuote := requireResult(t, callTool(t, plugin, "quote_server", eipArgs, "oc_auto", nil, nil))
	for _, bound := range []bool{false, true} {
		eipBound, diskFails = bound, bound
		reply := callTool(t, plugin, "create_server", eipArgs, "oc_auto", eipQuote, nil)
		requireCode(t, reply, "ops_outcome_unknown")
		contains(t, reply.Content, `{"kind":"ip","id":"eip-1"}`)
	}
	diskFails, pending = false, true // still bound to the address, not yet running
	original["preview"] = eipQuote
	// The system disk is named too; an unreadable disk does not hide the rest.
	for _, failing := range []bool{false, true} {
		diskFails = failing
		outcome := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_auto", nil, original))
		contains(t, outcome, `{"kind":"server","id":"i-1"}`)
		contains(t, outcome, `{"kind":"ip","id":"eip-1"}`)
		if strings.Contains(string(outcome), `{"kind":"disk","id":"d-1"}`) == failing {
			t.Errorf("disk read failing=%v: %s", failing, outcome)
		}
	}
	diskFails, eipBound, pending = false, false, false
	contains(t, requireResult(t, callTool(t, plugin, "reconcile", "", "oc_auto", nil, original)), `{"kind":"ip","id":"eip-1"}`)

	// A quote missing a price or naming an image with data disks is refused.
	for _, price := range []string{`{"TradePrice":0,"Currency":"CNY"}`, `{"TradePrice":0.5,"Currency":"USD"}`, `{"Currency":"CNY"}`} {
		bandwidth = price
		requireCode(t, callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil), "server_billing_unknown")
	}
	bandwidth, regular = `{"TradePrice":0.5,"Currency":"CNY"}`, "0"
	requireCode(t, callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil), "server_billing_unknown")
	regular, diskPrice = "0.2362", "0"
	requireCode(t, callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil), "server_billing_unknown")
	diskPrice, dataImage, sentTime = "0.029", true, ""
	requireCode(t, callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil), "mcp_input_invalid")
	refused := callTool(t, plugin, "create_server", args, "oc_auto", quote, nil)
	contains(t, refused.Content, `"notCreated":true`)
	if sentTime != "" {
		t.Fatal("an image with data disks was used")
	}

	// An image that lists no disks is accepted only when it is Alibaba Cloud's own.
	dataImage, unlistedOwner = false, "system"
	requireResult(t, callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil))
	requireResult(t, callTool(t, plugin, "create_server", args, "oc_auto", quote, nil))
	unlistedOwner = "self"
	custom := callTool(t, plugin, "quote_server", args, "oc_auto", nil, nil)
	requireCode(t, custom, "mcp_input_invalid")
	contains(t, custom.Content, `"field":"image"`)
	unlistedOwner = ""

	listed := requireResult(t, callTool(t, plugin, "list_resources", `{"region":"us-west-1","callId":"oc_auto"}`, "", nil, nil))
	contains(t, listed, `"releaseAt":"2030-01-02T03:04:00Z","callId":"oc_auto"`)

	const target = `{"region":"us-west-1","instanceId":"i-1"}`
	preview := requireResult(t, callTool(t, plugin, "preview_release_server", target, "oc_release", nil, nil))
	for _, want := range []string{`"id":"i-1"`, `"id":"d-1"`, `"id":"s-auto","parentId":"d-1","auto":true`,
		`"id":"s-user","parentId":"d-1"}`, `"id":"203.0.113.7","parentId":"i-1"`, `"id":"sg-1"`} {
		contains(t, preview, want)
	}
	// An empty read alone releases nothing; Alibaba Cloud has to answer.
	released = true
	elsewhere := strings.Replace(target, "us-west-1", "cn-hangzhou", 1)
	for _, code := range []string{"InvalidInstanceId.NotFound", "InvalidInstanceIds.NotFound"} {
		deleteStatus, deleteBody = 404, `{"Code":"`+code+`"}`
		contains(t, requireResult(t, callTool(t, plugin, "release_server", elsewhere, "oc_release", preview, nil)), `"alreadyReleased":true`)
	}
	// Keeping the system disk needs the instance, so nothing is requested.
	keep := strings.Replace(target, "}", `,"deleteDisks":false}`, 1)
	requireCode(t, callTool(t, plugin, "release_server", keep, "oc_release", preview, nil), "ops_outcome_unknown")
	deleteStatus, deleteBody = 200, `{"RequestId":"released"}`
	contains(t, requireResult(t, callTool(t, plugin, "release_server", target, "oc_release", preview, nil)), `"RequestId":"released"`)
	if deletes != 3 {
		t.Fatalf("release requests = %d, want 3", deletes)
	}
	released = false
	// A disk attached since the preview would go with the server.
	override = map[string]string{"DescribeDisks": `{"Disks":{"Disk":[{"DiskId":"d-late","Type":"data","DeleteWithInstance":true}]}}`}
	requireCode(t, callTool(t, plugin, "release_server", target, "oc_release", preview, nil), "ops_preview_stale")
	override = nil
	if deletes != 3 {
		t.Fatalf("release requests = %d, want 3", deletes)
	}
	release := map[string]any{"callId": "oc_release", "tool": "release_server", "status": "unknown", "preview": preview,
		"arguments": map[string]any{"region": "cn-hangzhou", "instanceId": "i-1"}}
	for _, tc := range []struct {
		empty int
		want  string
	}{{1, `"status":"unknown"`}, {3, `"status":"succeeded"`}} {
		emptyReads = tc.empty
		released = tc.empty == 3
		contains(t, requireResult(t, callTool(t, plugin, "reconcile", "", "oc_release", nil, release)), tc.want)
	}

	// notCreated needs a complete read that finds neither a server nor an address.
	const none, failed = `{"Instances":{"Instance":[]}}`, `{"Code":"InternalError"}`
	for _, tc := range []struct{ servers, addresses, want string }{
		{servers: none, want: `{"status":"unknown","notCreated":true}`},
		{servers: none, addresses: `{"TotalCount":1,"EipAddresses":{"EipAddress":[{"AllocationId":"eip-1"}]}}`,
			want: `{"status":"unknown","result":{"created":[{"kind":"ip","id":"eip-1"}]}}`},
		{servers: `{"Instances":{"Instance":[{"InstanceId":"i-1"},{"InstanceId":"i-2"}]}}`,
			want: `{"status":"unknown","result":{"created":[{"kind":"server","id":"i-1"},{"kind":"disk","id":"d-1"},{"kind":"server","id":"i-2"}]}}`},
		{servers: `{"Instances":{"Instance":[{"InstanceId":"i-1"},{"InstanceId":"i-2"}]}}`, addresses: failed,
			want: `{"status":"unknown","result":{"created":[{"kind":"server","id":"i-1"},{"kind":"disk","id":"d-1"},{"kind":"server","id":"i-2"}]}}`},
		{servers: failed},
		{servers: none, addresses: failed},
		{servers: `{}`},
		{servers: none, addresses: `{}`},
	} {
		override = map[string]string{"DescribeInstances": tc.servers, "DescribeEipAddresses": tc.addresses}
		reply := callTool(t, plugin, "reconcile", "", "oc_auto", nil, original)
		if tc.want == "" {
			requireCode(t, reply, "ops_outcome_unknown")
			if strings.Contains(string(reply.Content), "notCreated") {
				t.Errorf("a failed read says notCreated: %s", reply.Content)
			}
		} else if got := string(requireResult(t, reply)); got != tc.want {
			t.Errorf("servers %s: %s, want %s", tc.servers, got, tc.want)
		}
	}
	requireCode(t, callTool(t, plugin, "reconcile", "", "oc_auto", nil, nil), "mcp_input_invalid")
}
