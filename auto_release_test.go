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
	var noDisks, readFails, released bool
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
		switch args.Get("Action") {
		case "DescribeSpotAdvice":
			return reply(200, `{"AvailableSpotZones":{"AvailableSpotZone":[{"ZoneId":"us-west-1a","AvailableSpotResources":{"AvailableSpotResource":[{"InstanceType":"ecs.fixture","InterruptionRate":1}]}}]}}`)
		case "DescribePrice":
			if args.Get("ResourceType") == "bandwidth" {
				return reply(200, `{"PriceInfo":{"Price":{"TradePrice":0.5,"Currency":"CNY"}}}`)
			}
			compute := "0.2362"
			if args.Get("SpotStrategy") != "" {
				compute = "0.0213"
			}
			return reply(200, `{"PriceInfo":{"Price":{"TradePrice":0.05,"Currency":"CNY","DetailInfos":{"DetailInfo":[{"Resource":"instanceType","TradePrice":`+compute+`},{"Resource":"systemDisk","TradePrice":0.029}]}}}}`)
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
			if released {
				return reply(200, `{"Instances":{"Instance":[]}}`)
			}
			return reply(200, `{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-1","Status":"Running","AutoReleaseTime":"2030-01-02T03:04Z","PublicIpAddress":{"IpAddress":["203.0.113.7"]},"SecurityGroupIds":{"SecurityGroupId":["sg-1"]},"Tags":{"Tag":[{"TagKey":"kite-call","TagValue":"oc_auto"}]}}]}}`)
		case "DescribeDisks":
			if noDisks {
				return reply(200, `{"Disks":{"Disk":[]}}`)
			}
			return reply(200, `{"Disks":{"Disk":[{"DiskId":"d-1","Type":"system","DeleteWithInstance":true,"DeleteAutoSnapshot":true}]}}`)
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
		{name: "disks not visible", status: 200, body: ran, noDisks: true, code: "ops_outcome_unknown", known: `{"kind":"server","id":"i-1"},{"kind":"ip","id":"203.0.113.7"}`},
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
	const created = `"created":[{"kind":"server","id":"i-1"},{"kind":"disk","id":"d-1"},{"kind":"ip","id":"203.0.113.7"},{"kind":"security_group","id":"sg-1"}]`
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

	listed := requireResult(t, callTool(t, plugin, "list_resources", `{"region":"us-west-1","callId":"oc_auto"}`, "", nil, nil))
	contains(t, listed, `"releaseAt":"2030-01-02T03:04:00Z","callId":"oc_auto"`)

	const target = `{"region":"us-west-1","instanceId":"i-1"}`
	preview := requireResult(t, callTool(t, plugin, "preview_release_server", target, "oc_release", nil, nil))
	for _, want := range []string{`"id":"i-1"`, `"id":"d-1"`, `"id":"s-auto","parentId":"d-1","auto":true`,
		`"id":"s-user","parentId":"d-1"}`, `"id":"203.0.113.7","parentId":"i-1"`, `"id":"sg-1"`} {
		contains(t, preview, want)
	}
	released = true
	gone := requireResult(t, callTool(t, plugin, "release_server", target, "oc_release", preview, nil))
	contains(t, gone, `"alreadyReleased":true`)
}
