package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestAliyunCreateUsesApprovedQuote(t *testing.T) {
	price := "0.021258"
	var acquired, attached, released, bound, detached, failAllocation, missingBilling bool
	var checkStopPreviewBudget bool
	var runCount, dryCount, groupReads, groupDeletes, stoppedReads int
	var run url.Values
	releaseActions := []string{}
	var mutationStarted time.Time
	var checkBindWait bool
	name, status, billing := "web", "Stopped", "PayByBandwidth"
	category, level, extra, related, priceLevel := "cloud_essd", "PL2", "", "", ""
	assertMutationBudget := func(req *http.Request) {
		t.Helper()
		deadline, ok := req.Context().Deadline()
		const budget = 43 * time.Second
		if !ok || deadline.Before(mutationStarted.Add(budget)) || deadline.After(time.Now().Add(budget)) {
			t.Errorf("expected a %s call budget for %s, got deadline %v", budget, req.PostForm.Get("Action"), deadline)
		}
	}
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		response := func(body string) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if req.URL.Hostname() == "api.cloudflare.com" {
			if req.Method != "GET" || req.URL.Path != "/client/v4/ips" || req.Header.Get("Authorization") != "" {
				return nil, fmt.Errorf("unexpected Cloudflare network source request")
			}
			return response(`{"success":true,"result":{"ipv4_cidrs":["173.245.48.0/20"],"ipv6_cidrs":["2400:cb00::/32"],"etag":"fixture"}}`)
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		args := req.PostForm
		if args.Get("RegionId") == "cn-hangzhou" {
			switch args.Get("Action") {
			case "DescribeVSwitches":
				if args.Get("IsDefault") != "true" || args.Get("ZoneId") != "cn-hangzhou-h" {
					return nil, fmt.Errorf("generic profile no longer looks up the default subnet")
				}
				return response(`{"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-legacy","VpcId":"vpc-legacy","ZoneId":"cn-hangzhou-h"}]}}`)
			case "DescribeSecurityGroups":
				return response(`{"SecurityGroups":{"SecurityGroup":[{"SecurityGroupId":"sg-legacy","SecurityGroupName":"kite-servers","Tags":{"Tag":[{"TagKey":"kite-managed","TagValue":"1"},{"TagKey":"kite-call","TagValue":"oc_fixture"}]}}]}}`)
			case "DescribeSecurityGroupAttribute":
				return response(`{"InnerAccessPolicy":"Accept","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"22/22","Policy":"Accept","SourceCidrIp":"203.0.113.10/32"}]}}`)
			}
		}
		switch args.Get("Action") {
		case "QueryAccountBalance":
			return response(`{"Success":true,"Data":{"AvailableAmount":"200.00","Currency":"CNY"}}`)
		case "DescribeAvailableResource":
			if args.Get("SpotStrategy") != "SpotAsPriceGo" || args.Get("SpotDuration") != "0" {
				return nil, fmt.Errorf("spot inventory request lost strategy or duration")
			}
			return response(`{"AvailableZones":{"AvailableZone":[
				{"ZoneId":"us-west-1a","StatusCategory":"WithoutStock"},
				{"ZoneId":"us-west-1b","StatusCategory":"WithStock","AvailableResources":{"AvailableResource":[{"Type":"InstanceType","SupportedResources":{"SupportedResource":[{"Value":"ecs.e-c1m2.large","StatusCategory":"WithStock"}]}}]}}
			]}}`)
		case "DescribeSpotAdvice":
			return response(`{"AvailableSpotZones":{"AvailableSpotZone":[
				{"ZoneId":"us-west-1a","AvailableSpotResources":{"AvailableSpotResource":[{"InstanceType":"ecs.e-c1m2.large","InterruptionRate":0.1}]}},
				{"ZoneId":"us-west-1b","AvailableSpotResources":{"AvailableSpotResource":[{"InstanceType":"ecs.e-c1m2.large","InterruptionRate":2.06}]}}
			]}}`)
		case "DescribePrice":
			compute := price
			if args.Get("SpotStrategy") == "" {
				compute = "0.2362"
			}
			priceLevel = strings.Join(args["SystemDisk.PerformanceLevel"], ",")
			return response(fmt.Sprintf(`{"PriceInfo":{"Price":{"TradePrice":0.05278,"Currency":"CNY","DetailInfos":{"DetailInfo":[{"Resource":"instanceType","TradePrice":%s},{"Resource":"systemDisk","TradePrice":0.02916}%s]}}%s}}`, compute, extra, related))
		case "GetPayAsYouGoPrice":
			module, cost := args.Get("ModuleList.1.ModuleCode"), "0.5"
			if module == "InstanceRent" {
				cost = "0.03"
				if strings.Contains(args.Get("ModuleList.1.Config"), "BindedECS:BINDED") {
					cost = "0"
				}
			}
			return response(fmt.Sprintf(`{"Data":{"Currency":"CNY","ModuleDetails":{"ModuleDetail":[{"ModuleCode":%q,"UnitPrice":0,"CostAfterDiscount":%s}]}},"Code":"Success","Success":true}`, module, cost))
		case "DescribeVpcs":
			if args.Get("VpcId") == "vpc-website" {
				return response(`{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-website","Status":"Available"}]}}`)
			}
			return response(`{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
		case "CreateVpc":
			if args.Get("Tag.2.Value") != "cloudflare-https" || args.Get("Tag.3.Key") != "kite-call" {
				return nil, fmt.Errorf("VPC missing ownership or call tags")
			}
			return response(`{"VpcId":"vpc-website"}`)
		case "DescribeVSwitches":
			if args.Get("VSwitchId") == "vsw-website" {
				return response(`{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-website","VpcId":"vpc-website","ZoneId":"us-west-1b","Status":"Available"}]}}`)
			}
			if args.Get("VpcId") == "vpc-readback" && args.Get("IsDefault") == "true" && args.Get("RegionId") == "us-west-1" {
				return response(`{"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-readback","ZoneId":"us-west-1b"}]}}`)
			}
			return response(`{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
		case "CreateVSwitch":
			if args.Get("VpcId") != "vpc-website" || args.Get("ZoneId") != "us-west-1b" || args.Get("Tag.3.Key") != "kite-call" {
				return nil, fmt.Errorf("unexpected website subnet")
			}
			return response(`{"VSwitchId":"vsw-website"}`)
		case "DescribeSecurityGroups":
			if args.Get("Tag.1.Key") == "kite-call" && args.Get("Tag.1.Value") == "oc_network" && args.Get("RegionId") == "us-west-1" {
				return response(`{"SecurityGroups":{"SecurityGroup":[{"SecurityGroupId":"sg-readback","VpcId":"vpc-readback"}]}}`)
			}
			if args.Get("SecurityGroupId") == "sg-website" && groupDeletes == 0 {
				return response(`{"SecurityGroups":{"SecurityGroup":[{"SecurityGroupId":"sg-website","SecurityGroupName":"kite-servers-cf-https","Tags":{"Tag":[{"TagKey":"kite-managed","TagValue":"1"},{"TagKey":"kite-profile","TagValue":"cloudflare-https"},{"TagKey":"kite-call","TagValue":"oc_within_band"}]}}]}}`)
			}
			return response(`{"SecurityGroups":{"SecurityGroup":[]}}`)
		case "CreateSecurityGroup":
			if args.Get("VpcId") != "vpc-website" || args.Get("SecurityGroupName") != "kite-servers-cf-https" || args.Get("Tag.3.Key") != "kite-call" {
				return nil, fmt.Errorf("unexpected website security group")
			}
			return response(`{"SecurityGroupId":"sg-website"}`)
		case "ModifySecurityGroupPolicy":
			if args.Get("InnerAccessPolicy") != "Drop" {
				return nil, fmt.Errorf("no internal isolation")
			}
			return response(`{"RequestId":"fixture"}`)
		case "AuthorizeSecurityGroup":
			if args.Get("Permissions.1.PortRange") != "443/443" || args.Get("Permissions.1.SourceCidrIp") != "173.245.48.0/20" {
				return nil, fmt.Errorf("unexpected website ingress")
			}
			return response(`{"RequestId":"fixture"}`)
		case "DescribeSecurityGroupAttribute":
			if args.Get("Direction") != "ingress" {
				return nil, fmt.Errorf("security group rules were read in direction %q", args.Get("Direction"))
			}
			groupReads++
			return response(`{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"}]}}`)
		case "RunInstances":
			if args.Get("DryRun") == "true" {
				dryCount++
				return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"Code":"DryRunOperation","Message":"Request validation has been passed with DryRun flag set."}`))}, nil
			}
			runCount++
			assertMutationBudget(req)
			run = args
			return response(`{"InstanceIdSets":{"InstanceIdSet":["i-fixture"]}}`)
		case "DescribeInstances":
			if checkStopPreviewBudget {
				checkStopPreviewBudget = false
				if deadline, ok := req.Context().Deadline(); !ok || deadline.After(time.Now().Add(30*time.Second)) {
					t.Errorf("expected a 30 second preview_stop_server budget, got %v", deadline)
				}
			}
			if args.Get("InstanceIds") == `["i-missing"]` {
				return response(`{"TotalCount":0,"Instances":{"Instance":[]}}`)
			}
			if args.Get("InstanceIds") == `["i-start"]` {
				return response(fmt.Sprintf(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-start","InstanceName":%q,"Status":%q,"InstanceType":"ecs.e-c1m2.large","ImageId":"ubuntu-fixture","ZoneId":"us-west-1b","InstanceChargeType":"PostPaid","InternetChargeType":%q,"SpotStrategy":"NoSpot","InternetMaxBandwidthOut":5}]}}`, name, status, billing))
			}
			if args.Get("InstanceIds") == `["i-noname"]` {
				return response(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-noname","InstanceType":"ecs.e-c1m2.large","Status":"Running"}]}}`)
			}
			if args.Get("InstanceIds") == `["i-stopped"]` && args.Get("RegionId") == "us-west-1" {
				stoppedReads++
				return response(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-stopped","Status":"Stopped"}]}}`)
			}
			if args.Get("Tag.1.Value") == "oc_within_band" && args.Get("RegionId") != "us-west-1" {
				return nil, fmt.Errorf("creation readback did not use the frozen quote region")
			}
			if missingBilling {
				return response(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-fixture","InstanceType":"ecs.e-c1m2.large","ImageId":"ubuntu-fixture","ZoneId":"us-west-1b","InstanceChargeType":"PostPaid","SpotStrategy":"SpotAsPriceGo","InternetMaxBandwidthOut":0,"SpotDuration":0}]}}`)
			}
			if released {
				return response(`{"TotalCount":0,"Instances":{"Instance":[]}}`)
			}
			eip := "{}"
			if bound {
				eip = `{"AllocationId":"eip-fixture","IpAddress":"203.0.113.5"}`
			}
			return response(fmt.Sprintf(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-fixture","InstanceName":"fixture","Status":"Running","InstanceType":"ecs.e-c1m2.large","ImageId":"ubuntu-fixture","ZoneId":"us-west-1b","InstanceChargeType":"PostPaid","SpotStrategy":"SpotAsPriceGo","SpotDuration":0,"SpotInterruptionBehavior":"Stop","InternetMaxBandwidthOut":0,"EipAddress":%s,"SecurityGroupIds":{"SecurityGroupId":["sg-website"]}}]}}`, eip))
		case "StartInstance":
			if args.Get("InstanceId") != "i-fixture" || args.Get("RegionId") != "us-west-1" {
				return nil, fmt.Errorf("start did not use the frozen quote target")
			}
			return response(`{"RequestId":"start-fixture"}`)
		case "DescribeNetworkInterfaces":
			if args.Get("SecurityGroupId") != "sg-website" {
				return nil, fmt.Errorf("unexpected security group for interface lookup")
			}
			return response(`{"NetworkInterfaceSets":{"NetworkInterfaceSet":[]}}`)
		case "DeleteSecurityGroup":
			if !released || args.Get("SecurityGroupId") != "sg-website" {
				return nil, fmt.Errorf("unexpected security group deletion")
			}
			groupDeletes++
			return response(`{"RequestId":"group-fixture"}`)
		case "DescribeEipAddresses":
			if checkBindWait {
				checkBindWait = false
				if deadline, ok := req.Context().Deadline(); !ok || deadline.After(time.Now().Add(25*time.Second)) {
					t.Errorf("expected an EIP poll deadline within 25 seconds, got %v", deadline)
				}
			}
			if !acquired {
				return response(`{"TotalCount":0,"EipAddresses":{"EipAddress":[]}}`)
			}
			instance, status := "", "Available"
			if bound {
				instance, status = "i-fixture", "InUse"
			}
			return response(fmt.Sprintf(`{"TotalCount":1,"EipAddresses":{"EipAddress":[{"AllocationId":"eip-fixture","IpAddress":"203.0.113.5","Status":%q,"InstanceId":%q,"InstanceType":"EcsInstance","Bandwidth":"20","ISP":"BGP","InternetChargeType":"PayByTraffic","ChargeType":"PostPaid"}]}}`, status, instance))
		case "AllocateEipAddress":
			if failAllocation {
				return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(`{"Code":"InternalError"}`))}, nil
			}
			acquired = args.Get("Bandwidth") == "20" && args.Get("InternetChargeType") == "PayByTraffic" &&
				args.Get("ISP") == "BGP" && args.Get("Tag.1.Value") == run.Get("ClientToken")
			if !acquired {
				return nil, fmt.Errorf("EIP allocation does not match approved spec")
			}
			return response(`{"AllocationId":"eip-fixture","EipAddress":"203.0.113.5"}`)
		case "AssociateEipAddress":
			attached = args.Get("AllocationId") == "eip-fixture" && args.Get("InstanceId") == "i-fixture"
			bound = attached
			checkBindWait = true
			return response(`{"RequestId":"fixture"}`)
		case "DescribeDisks":
			if args.Get("InstanceId") == "i-start" {
				return response(fmt.Sprintf(`{"Disks":{"Disk":[{"DiskId":"d-start","Type":"system","Size":40,"Category":%q,"PerformanceLevel":%q,"DiskChargeType":"PostPaid"}]}}`, category, level))
			}
			return response(`{"Disks":{"Disk":[{"DiskId":"d-fixture","DiskName":"system","Type":"system","Size":40,"Category":"cloud_essd_entry","DiskChargeType":"PostPaid","DeleteWithInstance":true}]}}`)
		case "DescribeSnapshots":
			return response(`{"Snapshots":{"Snapshot":[]}}`)
		case "UnassociateEipAddress":
			detached, bound = true, false
			releaseActions = append(releaseActions, "unbind")
			return response(`{"RequestId":"fixture"}`)
		case "ReleaseEipAddress":
			if !detached {
				return nil, fmt.Errorf("EIP released while bound")
			}
			acquired = false
			releaseActions = append(releaseActions, "release IP")
			return response(`{"RequestId":"fixture"}`)
		case "DeleteInstances":
			assertMutationBudget(req)
			released = true
			releaseActions = append(releaseActions, "release ECS")
			return response(`{"RequestId":"fixture"}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", args.Get("Action"))
	})

	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40,"bandwidthMbps":20,"spot":{"strategy":"SpotAsPriceGo","durationHours":0,"interruption":"Stop"},"systemDiskCategory":"cloud_essd_entry","publicIp":"eip","ingress":"cloudflare-https","metadataTokens":"required","tags":{"lumenlan":"core-env"}}`
	quote := func(arguments, id string, preview json.RawMessage) toolReply {
		return callTool(t, plugin, "quote_server", arguments, id, preview, nil)
	}
	requireCode(t, quote(strings.Replace(args, "lumenlan", "kite-call", 1), "", nil), "mcp_input_invalid")

	const startTarget = `{"region":"us-west-1","instanceId":"i-start"}`
	startCard := func() (string, string) {
		raw := requireResult(t, callTool(t, plugin, "preview_start_server", startTarget, "", nil, nil))
		var card struct {
			HashFields json.RawMessage `json:"hashFields"`
		}
		if err := json.Unmarshal(raw, &card); err != nil {
			t.Fatal(err)
		}
		return string(raw), string(card.HashFields)
	}
	requireCode(t, callTool(t, plugin, "preview_start_server", startTarget, "", nil, nil), "server_billing_unknown")
	billing = "PayByTraffic"
	card, stoppedHash := startCard()
	contains(t, json.RawMessage(card), `"lines":[{"zh":"web · i-start · us-west-1","en":"web · i-start · us-west-1"}`)
	if _, again := startCard(); again != stoppedHash {
		t.Fatalf("hashFields changed with the same state: %s, %s", stoppedHash, again)
	}
	status = "Starting"
	if _, changedHash := startCard(); changedHash == stoppedHash {
		t.Fatalf("hashFields did not follow the instance state: %s", changedHash)
	}
	name = ""
	card, _ = startCard()
	contains(t, json.RawMessage(card), `"lines":[{"zh":"i-start · us-west-1","en":"i-start · us-west-1"}`)
	if priceLevel != "PL2" {
		t.Fatalf("start price asked for disk level %q, want PL2", priceLevel)
	}
	level = "PL3"
	requireCode(t, callTool(t, plugin, "preview_start_server", startTarget, "", json.RawMessage(card), nil), "ops_preview_stale")
	level = ""
	requireCode(t, callTool(t, plugin, "preview_start_server", startTarget, "", nil, nil), "server_billing_unknown")
	category, level = "cloud_ssd", "PL0"
	if startCard(); priceLevel != "" {
		t.Fatalf("non-ESSD disk priced with level %q", priceLevel)
	}
	for _, amount := range []string{"0.5", `"n/a"`} {
		extra = `,{"Resource":"image","TradePrice":` + amount + `}`
		requireCode(t, callTool(t, plugin, "preview_start_server", startTarget, "", nil, nil), "server_billing_unknown")
	}
	extra = `,{"Resource":"image","TradePrice":0},{"Resource":"bandwidth","TradePrice":0.8}`
	card, _ = startCard()
	contains(t, json.RawMessage(card), `"开机后新增运行费 CNY 0.2362/时"`)
	extra, related = "", `,"RelatedPrice":{"MarketplaceImagePrice":{"TradePrice":100}}`
	requireCode(t, callTool(t, plugin, "preview_start_server", startTarget, "", nil, nil), "server_billing_unknown")
	related = ""

	frozen := requireResult(t, quote(args, "oc_stale", nil))
	contains(t, frozen, "0.0213")
	if priceLevel != "" {
		t.Fatalf("create quote asked for disk level %q", priceLevel)
	}
	if strings.Contains(string(frozen), "instanceId") || strings.Contains(string(frozen), "· us-west-1") {
		t.Fatalf("create quote names an instance: %s", frozen)
	}
	price = "0.032"
	requireCode(t, quote(args, "oc_stale", frozen), "ops_preview_stale")
	requireCode(t, callTool(t, plugin, "create_server", args, "oc_missing_preview", json.RawMessage(`{}`), nil), "ops_preview_stale")
	if runCount != 0 {
		t.Fatal("instances created before quote confirmation")
	}

	const approvedID = "oc_within_band"
	price = "0.021258"
	frozen = requireResult(t, quote(args, approvedID, nil))
	changed := `{"region":"cn-hangzhou","instanceType":"changed","bandwidthMbps":1,"quoteId":"fixture-quote"}`
	price = "0.024"
	confirmed := requireResult(t, quote(changed, approvedID, frozen))
	mutationStarted = time.Now()
	receipt := requireResult(t, callTool(t, plugin, "create_server", changed, approvedID, confirmed, nil))
	if groupReads != 1 || dryCount != 1 || runCount != 1 || !acquired || !attached {
		t.Fatalf("group/dry/real counts %d/%d/%d, acquired %v, attached %v", groupReads, dryCount, runCount, acquired, attached)
	}
	if run.Get("ClientToken") != approvedID {
		t.Fatalf("client token = %q, want %q", run.Get("ClientToken"), approvedID)
	}
	want := map[string]string{"RegionId": "us-west-1", "ZoneId": "us-west-1b", "InstanceType": "ecs.e-c1m2.large", "SpotStrategy": "SpotAsPriceGo",
		"SpotDuration": "0", "SpotInterruptionBehavior": "Stop", "SystemDisk.Category": "cloud_essd_entry", "InternetMaxBandwidthOut": "0",
		"HttpTokens": "required", "VSwitchId": "vsw-website", "SecurityGroupId": "sg-website", "Tag.2.Key": "lumenlan", "Tag.2.Value": "core-env"}
	for field, value := range want {
		if run.Get(field) != value {
			t.Errorf("%s = %q, want %q", field, run.Get(field), value)
		}
	}

	contains(t, receipt, `"computePerHour":0.024`)
	contains(t, receipt, `"eipId":"eip-fixture"`)
	const target = `{"region":"us-west-1","instanceId":"i-fixture"}`
	ingressPreview := requireResult(t, callTool(t, plugin, "preview_sync_ingress_profile", target, "oc_ingress", nil, nil))
	contains(t, ingressPreview, `"Port":"443/443"`)
	contains(t, ingressPreview, `"CIDR":"173.245.48.0/20"`)
	contains(t, ingressPreview, `"zh":"目标服务器：fixture（us-west-1）"`)
	contains(t, ingressPreview, `"en":"Target server: fixture (us-west-1)"`)
	contains(t, ingressPreview, `"zh":"当前 443 规则与 Cloudflare 公布的网段一致，无增删变更。"`)
	contains(t, ingressPreview, `"en":"Current HTTPS 443 rules already match Cloudflare’s published ranges; no changes."`)
	contains(t, ingressPreview, `现有 SSH 规则保留`)
	ingress := requireResult(t, callTool(t, plugin, "sync_ingress_profile", target, "oc_ingress", ingressPreview, nil))
	contains(t, ingress, `"securityGroupMatches":true`)
	checked := requireResult(t, callTool(t, plugin, "check_ingress_profile",
		`{"region":"us-west-1","instanceId":"i-fixture","realIpCidrs":["173.245.48.0/20","173.245.48.0/20"]}`, "oc_ingress", nil, nil))
	contains(t, checked, `"nginxRealIP":"matches"`)

	start := requireResult(t, callTool(t, plugin, "preview_start_server", target, "", nil, nil))
	contains(t, start, "0.0240")
	checkStopPreviewBudget = true
	stopPreview := requireResult(t, callTool(t, plugin, "preview_stop_server", target, "", nil, nil))
	contains(t, stopPreview, `"zh":"停止服务器"`)
	contains(t, stopPreview, `"en":"Stop server"`)
	contains(t, stopPreview, `{"zh":"fixture · ecs.e-c1m2.large · us-west-1","en":"fixture · ecs.e-c1m2.large · us-west-1"}`)
	for _, fragment := range []string{
		"云盘和固定公网 IP 等保留资源仍会持续计费",
		"按量付费实例若未开启节省停机模式，计算资源也会继续计费",
		"以阿里云页面为准",
	} {
		contains(t, stopPreview, fragment)
	}
	for _, fragment := range []string{
		"Disks and retained resources such as fixed public IPs keep being billed after the server stops",
		"for pay-as-you-go instances, compute resources also keep being billed unless economical stop mode is enabled",
		"Check Alibaba Cloud for the actual charges",
	} {
		contains(t, stopPreview, fragment)
	}
	if strings.Contains(string(stopPreview), "StopInstance") || strings.Contains(string(stopPreview), "StoppedMode") {
		t.Fatalf("stop preview exposes internal API names: %s", stopPreview)
	}
	fallbackStop := requireResult(t, callTool(t, plugin, "preview_stop_server", `{"region":"us-west-1","instanceId":"i-noname"}`, "", nil, nil))
	contains(t, fallbackStop, `{"zh":"i-noname · ecs.e-c1m2.large · us-west-1","en":"i-noname · ecs.e-c1m2.large · us-west-1"}`)
	requireCode(t, callTool(t, plugin, "preview_stop_server", `{"region":"us-west-1","instanceId":"i-missing"}`, "", nil, nil), "not_found")
	const otherTarget = `{"region":"cn-hangzhou","instanceId":"i-other"}`
	startConfirmed := requireResult(t, callTool(t, plugin, "preview_start_server", otherTarget, "oc_start", start, nil))
	startReceipt := requireResult(t, callTool(t, plugin, "start_server", otherTarget, "oc_start", startConfirmed, nil))
	contains(t, startReceipt, `"RequestId":"start-fixture"`)
	contains(t, startReceipt, `"computePerHour":0.024`)
	stop := map[string]any{
		"callId": "oc_stop", "tool": "stop_server", "status": "unknown",
		"arguments": json.RawMessage(`{"region":"us-west-1","instanceId":"i-stopped"}`),
	}
	stopped := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_stop", nil, stop))
	contains(t, stopped, `"status":"succeeded"`)
	if stoppedReads != 1 {
		t.Fatalf("stopped instance readbacks = %d, want 1", stoppedReads)
	}
	network := map[string]any{
		"callId": "oc_network", "tool": "ensure_network", "status": "unknown",
		"arguments": json.RawMessage(`{"region":"us-west-1","instanceType":"ecs.fixture"}`),
	}
	networkReceipt := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_network", nil, network))
	contains(t, networkReceipt, `"status":"succeeded"`)
	contains(t, networkReceipt, `"SubnetID":"vsw-readback"`)
	missingBilling = true
	requireCode(t, callTool(t, plugin, "preview_start_server", target, "", nil, nil), "server_billing_unknown")
	missingBilling = false

	const attach = `{"region":"us-west-1","instanceId":"i-fixture","eipId":"eip-fixture"}`
	attachPreview := requireResult(t, callTool(t, plugin, "preview_associate_eip", attach, "oc_attach", nil, nil))
	escaped := json.RawMessage(strings.Replace(string(attachPreview), `"eip-fixture"`, `"\u0065ip-fixture"`, 1))
	attachReceipt := requireResult(t, callTool(t, plugin, "associate_eip", attach, "oc_attach", escaped, nil))
	contains(t, attachReceipt, `"eipId":"eip-fixture"`)
	staleAttach := json.RawMessage(strings.Replace(string(attachPreview), `"eip-fixture"`, `"eip-other"`, 1))
	requireCode(t, callTool(t, plugin, "associate_eip", attach, "oc_attach", staleAttach, nil), "ops_preview_stale")

	const release = `{"region":"us-west-1","instanceId":"i-fixture","deleteDisks":true,"releaseEip":true}`
	releasePreview := requireResult(t, callTool(t, plugin, "preview_release_server", release, "oc_release", nil, nil))
	contains(t, releasePreview, `"deleteGroups":["sg-website"]`)
	cleanup := map[string]any{"callId": "oc_release", "tool": "release_server", "status": "succeeded", "preview": releasePreview}
	requireCode(t, callTool(t, plugin, "reconcile", target, "oc_release", start, cleanup), "mcp_input_invalid")

	cleanup["arguments"] = json.RawMessage(release)
	stillPresent := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_release", nil, cleanup))
	contains(t, stillPresent, `"status":"unknown"`)
	if groupDeletes != 0 {
		t.Fatal("security group deleted before the instance was released")
	}

	mutationStarted = time.Now()
	requireResult(t, callTool(t, plugin, "release_server", release, "oc_release", releasePreview, nil))
	if !slices.Equal(releaseActions, []string{"unbind", "release IP", "release ECS"}) {
		t.Fatalf("unexpected release sequence: %v", releaseActions)
	}
	cleaned := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_release", nil, cleanup))
	contains(t, cleaned, `"status":"succeeded"`)
	alreadyCleaned := requireResult(t, callTool(t, plugin, "reconcile", "", "oc_release", nil, cleanup))
	contains(t, alreadyCleaned, `"status":"succeeded"`)
	if groupDeletes != 1 {
		t.Fatalf("security group deletions = %d, want 1", groupDeletes)
	}

	// The real reconciliation entry must refuse to treat an ECS without its quoted EIP as settled.
	released, failAllocation = false, true
	reconcile := map[string]any{
		"callId": approvedID, "tool": "create_server", "status": "unknown",
		"arguments": json.RawMessage(changed), "preview": confirmed,
	}
	reply := callTool(t, plugin, "reconcile", "", approvedID, nil, reconcile)
	// A failed readback does not settle the original operation.
	if !reply.IsError {
		contains(t, requireResult(t, reply), `"status":"unknown"`)
	} else {
		requireCode(t, reply, "ops_outcome_unknown")
	}
	settled := map[string]any{"callId": approvedID, "tool": "create_server", "status": "succeeded"}
	contains(t, requireResult(t, callTool(t, plugin, "reconcile", "", approvedID, nil, settled)), `"status":"succeeded"`)

	const generic = `{"region":"cn-hangzhou","zone":"cn-hangzhou-h","instanceType":"ecs.e-c1m1.large","image":"ubuntu-fixture","name":"generic","diskGiB":40,"bandwidthMbps":5,"ingress":"ssh-relay","sshCidrs":["203.0.113.10/32"]}`
	genericPreview := requireResult(t, quote(generic, "oc_generic", nil))
	mutationStarted = time.Now()
	requireResult(t, callTool(t, plugin, "create_server", generic, "oc_generic", genericPreview, nil))
	if runCount != 2 || dryCount != 1 {
		t.Fatalf("generic create real/dry counts = %d/%d, want 2/1", runCount, dryCount)
	}
	wantLegacy := url.Values{
		"Action": {"RunInstances"}, "Version": {"2014-05-26"}, "RegionId": {"cn-hangzhou"}, "Format": {"JSON"},
		"InstanceType": {"ecs.e-c1m1.large"}, "ImageId": {"ubuntu-fixture"}, "InstanceName": {"generic"}, "ZoneId": {"cn-hangzhou-h"},
		"SystemDisk.Size": {"40"}, "InstanceChargeType": {"PostPaid"}, "Amount": {"1"}, "MinAmount": {"1"},
		"InternetChargeType": {"PayByTraffic"}, "InternetMaxBandwidthOut": {"5"}, "VSwitchId": {"vsw-legacy"}, "SecurityGroupId": {"sg-legacy"},
		"ClientToken": {"oc_generic"}, "Tag.1.Key": {"kite-call"}, "Tag.1.Value": {"oc_generic"}, "UserData": {""},
	}
	for _, auth := range []string{"AccessKeyId", "Signature", "SignatureNonce", "SignatureMethod", "SignatureVersion", "Timestamp"} {
		run.Del(auth)
	}

	if !reflect.DeepEqual(wantLegacy, run) {
		t.Fatalf("generic create request = %v, want %v", run, wantLegacy)
	}

	t.Run("ingress preview lists target and 443 changes", func(t *testing.T) {
		instanceName := "web-front"
		plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
			response := func(body string) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if req.URL.Hostname() == "api.cloudflare.com" {
				if req.Method != http.MethodGet || req.URL.Path != "/client/v4/ips" || req.Header.Get("Authorization") != "" {
					return nil, fmt.Errorf("unexpected Cloudflare network source request")
				}
				return response(`{"success":true,"result":{"ipv4_cidrs":["173.245.48.0/20","198.51.100.0/24"],"ipv6_cidrs":[],"etag":"fixture"}}`)
			}
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			switch req.PostForm.Get("Action") {
			case "DescribeInstances":
				return response(fmt.Sprintf(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-website","InstanceName":%q,"Status":"Running","InstanceType":"ecs.e-c1m2.large","SecurityGroupIds":{"SecurityGroupId":["sg-website"]}}]}}`, instanceName))
			case "DescribeSecurityGroups":
				if req.PostForm.Get("SecurityGroupId") != "sg-website" {
					return nil, fmt.Errorf("unexpected security group query")
				}
				return response(`{"SecurityGroups":{"SecurityGroup":[{"SecurityGroupId":"sg-website","SecurityGroupName":"kite-servers-cf-https","Tags":{"Tag":[{"TagKey":"kite-managed","TagValue":"1"},{"TagKey":"kite-profile","TagValue":"cloudflare-https"},{"TagKey":"kite-call","TagValue":"oc_website"}]}}]}}`)
			case "DescribeSecurityGroupAttribute":
				return response(`{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[
					{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"103.21.244.0/22"},
					{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"},
					{"Direction":"ingress","IpProtocol":"TCP","PortRange":"22/22","Policy":"Accept","SourceCidrIp":"203.0.113.0/24"}
				]}}`)
			}
			return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", req.PostForm.Get("Action"))
		})
		preview := requireResult(t, callTool(t, plugin, "preview_sync_ingress_profile", `{"region":"us-west-1","instanceId":"i-website"}`, "", nil, nil))
		contains(t, preview, `"zh":"目标服务器：web-front（us-west-1）"`)
		contains(t, preview, `"en":"Target server: web-front (us-west-1)"`)
		contains(t, preview, `"zh":"将新增放开的 443 网段：198.51.100.0/24"`)
		contains(t, preview, `"en":"HTTPS 443 ranges to allow: 198.51.100.0/24"`)
		contains(t, preview, `"zh":"将撤销的 443 网段：103.21.244.0/22"`)
		contains(t, preview, `"en":"HTTPS 443 ranges to remove: 103.21.244.0/22"`)
		contains(t, preview, `现有 SSH 规则保留`)
		var parsed struct {
			HashFields []json.RawMessage `json:"hashFields"`
		}
		if err := json.Unmarshal(preview, &parsed); err != nil || len(parsed.HashFields) != 3 {
			t.Fatalf("ingress preview hashFields changed: %s", preview)
		}
		instanceName = ""
		fallback := requireResult(t, callTool(t, plugin, "preview_sync_ingress_profile", `{"region":"us-west-1","instanceId":"i-website"}`, "", nil, nil))
		contains(t, fallback, `"zh":"目标服务器：i-website（us-west-1）"`)
		contains(t, fallback, `"en":"Target server: i-website (us-west-1)"`)
	})
}

func TestAliyunAccountAndDNS(t *testing.T) {
	var regionReads int
	var readTime time.Duration // what the last server or region list had left
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		body := ""
		switch req.PostForm.Get("Action") {
		case "QueryAccountBalance":
			if req.URL.Host != "business.aliyuncs.com" {
				return nil, fmt.Errorf("wrong billing host %q", req.URL.Host)
			}
			body = `{"Success":true,"Data":{"AvailableAmount":"200.00","Currency":"CNY"}}`
		case "QueryBillOverview":
			if req.URL.Host != "business.aliyuncs.com" || len(req.PostForm.Get("BillingCycle")) != 7 {
				return nil, fmt.Errorf("missing billing month")
			}
			body = `{"Success":true,"Data":{"PretaxAmount":"1.25","Currency":"CNY"}}`
		case "DescribeDomainRecords":
			if req.URL.Host != "alidns.aliyuncs.com" || req.PostForm.Get("DomainName") != "example.test" ||
				req.PostForm.Get("PageNumber") != "1" || req.PostForm.Get("PageSize") != "50" {
				return nil, fmt.Errorf("unexpected DNS query")
			}
			body = `{"TotalCount":1,"DomainRecords":{"Record":[{"RecordId":"fixture-record","RR":"www","Type":"A","Value":"203.0.113.10"}]}}`
		case "DescribeInstances":
			deadline, _ := req.Context().Deadline()
			readTime = time.Until(deadline)
			body = `{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-fixture","InstanceName":"web","InstanceType":"ecs.e-c1m2.large","Status":"Running"}]}}`
		case "DescribeRegions":
			regionReads++
			deadline, _ := req.Context().Deadline()
			readTime = time.Until(deadline)
			body = `{"Regions":{"Region":[{"RegionId":"cn-beijing","LocalName":"华北2（北京）"},{"RegionId":"xx-new-1","LocalName":"虚构地域"},{"RegionId":"cn-hangzhou","LocalName":"华东1（杭州）"},{"RegionId":"xx-new-2"},{"LocalName":"虚构空编号"}]}}`
		default:
			return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", req.PostForm.Get("Action"))
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	account := requireResult(t, callTool(t, plugin, "get_account", "", "", nil, nil))
	contains(t, account, `"account":"Alibaba Cloud"`)
	billing := requireResult(t, callTool(t, plugin, "get_billing", "", "", nil, nil))
	contains(t, billing, `"balance":{"amountMinor":20000,"currency":"CNY"}`)
	contains(t, billing, `"monthToDate":{"amountMinor":125,"currency":"CNY"}`)
	dns := requireResult(t, callTool(t, plugin, "list_dns_records", `{"domain":"example.test"}`, "", nil, nil))
	contains(t, dns, `"RecordId":"fixture-record"`)
	requireCode(t, callTool(t, plugin, "list_dns_records", "{}", "", nil, nil), "mcp_input_invalid")

	fetched := regexp.MustCompile(`"fetchedAt":"[^"]+"`)
	list := func(args string) string {
		reply := requireResult(t, callTool(t, plugin, "list_resources", args, "", nil, nil))
		return fetched.ReplaceAllString(string(reply), `"fetchedAt":"T"`)
	}
	const rows = `"status":"ok","total":1,"rows":[{"id":"i-fixture","kind":"server","name":"web","state":"running","region":"cn-hangzhou","detail":"ecs.e-c1m2.large","actions":["start","stop","release"]}],"fetchedAt":"T"`
	if got, want := list(`{}`), `{`+rows+`}`; got != want || readTime <= 12*time.Second {
		t.Fatalf("list without region = %s (%s left), want %s", got, readTime, want)
	}
	want := `{"kinds":[{"kind":"server","status":"ok","count":1}],` + rows + `,"regions":[{"id":"cn-hangzhou","name":{"zh":"杭州","en":"Hangzhou"}}]}`
	if got := list(`{"region":"cn-hangzhou"}`); got != want || readTime > 12*time.Second {
		t.Fatalf("list of one region = %s (%s left), want %s", got, readTime, want)
	}
	want = `{"status":"ok","total":0,"rows":[],"fetchedAt":"T","regions":[{"id":"cn-hangzhou","name":{"zh":"杭州","en":"Hangzhou"}},{"id":"cn-beijing","name":{"zh":"北京","en":"Beijing"}},{"id":"xx-new-1","name":{"zh":"虚构地域","en":"虚构地域"}},{"id":"xx-new-2"}]}`
	if got := list(`{"kind":"region"}`); got != want || regionReads != 1 || readTime > 12*time.Second {
		t.Fatalf("region list = %s after %d reads (%s left), want %s", got, regionReads, readTime, want)
	}

	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"503", `{"Code":"InternalError"}`, "ops_outcome_unknown", http.StatusServiceUnavailable},
		{"truncated JSON", `{"RequestId":`, "ops_outcome_unknown", http.StatusOK},
		{"incomplete body", "", "ops_outcome_unknown", http.StatusOK},
		{"oversized body", strings.Repeat(" ", 1<<20) + "{}", "ops_outcome_unknown", http.StatusOK},
		{"connection interrupted", "", "ops_outcome_unknown", 0},
		{"mapped 4xx", `{"Code":"QuotaExceeded"}`, "server_quota_exceeded", http.StatusBadRequest},
		{"mapped 503", `{"Code":"QuotaExceeded"}`, "server_quota_exceeded", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin, err := newPlugin(func(req *http.Request) (*http.Response, error) {
				if req.ParseForm() != nil || req.PostForm.Get("Action") != "StopInstance" {
					t.Fatal("expected a stop request")
				}
				if tc.status == 0 {
					return nil, &url.Error{Op: "Post", Err: io.ErrUnexpectedEOF}
				}
				var body io.Reader = strings.NewReader(tc.body)
				if tc.name == "incomplete body" {
					body = iotest.ErrReader(io.ErrUnexpectedEOF)
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(body)}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			requireCode(t, callTool(t, plugin, "stop_server", `{"instanceId":"i-fixture","region":"us-west-1"}`, "oc_stop", nil, nil), tc.code)
		})
	}
}

const websiteCreatePreview = `{"serverQuote":{"spec":{"region":"us-west-1","zone":"us-west-1b","image":"ubuntu-fixture","instanceType":"ecs.e-c1m2.large","diskGiB":40,"bandwidthMbps":3,"spot":{"strategy":"SpotWithPriceLimit","priceLimit":0.12,"durationHours":0,"interruption":"Terminate"},"publicIp":"ephemeral","ingress":"cloudflare-https","metadataTokens":"required","systemDiskCategory":"cloud_essd_entry","tags":{"lumenlan":"core-env"},"cloudflare":{"ipv4":["173.245.48.0/20"],"etag":"fixture","sha256":"fixture"}},"prices":{"currency":"CNY","computePerHour":"0.0213","diskPerHour":"0.029","onDemandPerHour":"0.2654"}}}`

// A website server create survives a VPC and VSwitch that start Pending, and
// never sends one ClientToken for two different API actions.
func TestAliyunCreateWaitsForNetworkAndUsesDistinctActionTokens(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	for _, reuse := range []bool{false, true} {
		name := "new vpc"
		if reuse {
			name = "reused vpc"
		}
		t.Run(name, func(t *testing.T) {
			var vpcPolls, switchPolls, groupReads int
			var vpcCreated bool
			tokens := map[string]string{}
			plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
				response := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if err := req.ParseForm(); err != nil {
					return nil, err
				}
				form := req.PostForm
				if token := form.Get("ClientToken"); token != "" {
					if len(token) > 64 {
						return nil, fmt.Errorf("client token longer than 64 characters: %d", len(token))
					}
					fingerprint := form.Get("Action") + " " + form.Encode()
					if previous, ok := tokens[token]; ok && previous != fingerprint {
						return response(http.StatusBadRequest, `{"Code":"IdempotentParameterMismatch","Message":"client token reused"}`)
					}
					tokens[token] = fingerprint
				}
				switch form.Get("Action") {
				case "DescribeVpcs":
					if form.Get("VpcId") == "vpc-fixture" {
						vpcPolls++
						status := "Pending"
						if vpcPolls > 1 {
							status = "Available"
						}
						return response(http.StatusOK, fmt.Sprintf(`{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-fixture","Status":%q}]}}`, status))
					}
					if reuse {
						return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-fixture","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
				case "CreateVpc":
					if reuse {
						return nil, fmt.Errorf("reused VPC was created again")
					}
					vpcCreated = true
					if form.Get("Tag.2.Value") != "cloudflare-https" {
						return nil, fmt.Errorf("unexpected VPC create parameters")
					}
					return response(http.StatusOK, `{"VpcId":"vpc-fixture"}`)
				case "DescribeVSwitches":
					if form.Get("VSwitchId") == "vsw-fixture" {
						switchPolls++
						status := "Pending"
						if switchPolls > 1 {
							status = "Available"
						}
						return response(http.StatusOK, fmt.Sprintf(`{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-fixture","VpcId":"vpc-fixture","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":%q}]}}`, status))
					}
					return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
				case "CreateVSwitch":
					if form.Get("ZoneId") != "us-west-1b" || form.Get("CidrBlock") != "192.168.0.0/24" {
						return nil, fmt.Errorf("unexpected VSwitch create parameters")
					}
					return response(http.StatusOK, `{"VSwitchId":"vsw-fixture"}`)
				case "DescribeSecurityGroups":
					return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
				case "CreateSecurityGroup":
					if form.Get("VpcId") != "vpc-fixture" || form.Get("SecurityGroupName") != "kite-servers-cf-https" {
						return nil, fmt.Errorf("unexpected security group create")
					}
					return response(http.StatusOK, `{"SecurityGroupId":"sg-fixture"}`)
				case "ModifySecurityGroupPolicy":
					if form.Get("InnerAccessPolicy") != "Drop" {
						return nil, fmt.Errorf("no internal isolation")
					}
					return response(http.StatusOK, `{}`)
				case "AuthorizeSecurityGroup":
					if form.Get("Permissions.1.PortRange") != "443/443" || form.Get("Permissions.1.SourceCidrIp") != "173.245.48.0/20" {
						return nil, fmt.Errorf("unexpected website ingress")
					}
					return response(http.StatusOK, `{}`)
				case "DescribeSecurityGroupAttribute":
					if form.Get("Direction") != "ingress" {
						return nil, fmt.Errorf("security group rules read in direction %q", form.Get("Direction"))
					}
					groupReads++
					return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"}]}}`)
				case "RunInstances":
					if form.Get("DryRun") == "true" {
						return response(http.StatusBadRequest, `{"Code":"DryRunOperation"}`)
					}
					if form.Get("VSwitchId") != "vsw-fixture" || form.Get("SecurityGroupId") != "sg-fixture" {
						return nil, fmt.Errorf("instance started without the prepared network")
					}
					return response(http.StatusOK, `{"InstanceIdSets":{"InstanceIdSet":["i-fixture"]}}`)
				}
				return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
			})
			requireResult(t, callTool(t, plugin, "create_server", args, "oc_network_fixture", json.RawMessage(websiteCreatePreview), nil))
			if vpcCreated == reuse {
				t.Fatalf("CreateVpc called=%v, reused=%v", vpcCreated, reuse)
			}
			if !reuse && vpcPolls < 2 {
				t.Fatalf("VPC readiness polls = %d, want at least 2", vpcPolls)
			}
			if switchPolls < 2 {
				t.Fatalf("VSwitch readiness polls = %d, want at least 2", switchPolls)
			}
			if groupReads == 0 {
				t.Fatal("security group rules were not read back")
			}
		})
	}
}

// A failed create waits for the resources it made to become deletable and
// removes them in order, without deleting a VPC the call reused.
func TestAliyunCreateFailureWaitsForCleanupAndKeepsReusedVPC(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	for _, reuse := range []bool{false, true} {
		name := "created vpc"
		if reuse {
			name = "reused vpc"
		}
		t.Run(name, func(t *testing.T) {
			var failed bool
			var vpcPolls, switchGonePolls, vpcDeleteAttempts int
			var vswitchWaitSeen bool
			var deleteOrder []string
			plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
				response := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if err := req.ParseForm(); err != nil {
					return nil, err
				}
				form := req.PostForm
				switch form.Get("Action") {
				case "DescribeVpcs":
					vpcID := form.Get("VpcId")
					if vpcID == "vpc-clean" {
						if vpcDeleteAttempts > 0 {
							return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
						}
						vpcPolls++
						status := "Pending"
						if vpcPolls > 1 {
							status = "Available"
						}
						return response(http.StatusOK, fmt.Sprintf(`{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-clean","Status":%q}]}}`, status))
					}
					if vpcID == "vpc-reused" {
						if vpcDeleteAttempts > 0 {
							return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
						}
						return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-reused","Status":"Available"}]}}`)
					}
					if reuse {
						return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-reused","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
				case "CreateVpc":
					if reuse {
						return nil, fmt.Errorf("reused VPC was created again")
					}
					return response(http.StatusOK, `{"VpcId":"vpc-clean"}`)
				case "DescribeVSwitches":
					if form.Get("VSwitchId") == "vsw-clean" {
						if failed {
							switchGonePolls++
							if switchGonePolls == 1 {
								return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-clean","Status":"Pending"}]}}`)
							}
							return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
						}
						vswitchWaitSeen = true
						return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-clean","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
				case "CreateVSwitch":
					return response(http.StatusOK, `{"VSwitchId":"vsw-clean"}`)
				case "DescribeSecurityGroups":
					return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
				case "CreateSecurityGroup":
					return response(http.StatusOK, `{"SecurityGroupId":"sg-clean"}`)
				case "ModifySecurityGroupPolicy":
					return response(http.StatusOK, `{}`)
				case "AuthorizeSecurityGroup":
					failed = true
					return response(http.StatusBadRequest, `{"Code":"InvalidParam.SourceCidrIp","Message":"bad rule"}`)
				case "DeleteSecurityGroup":
					deleteOrder = append(deleteOrder, "security_group")
					return response(http.StatusOK, `{}`)
				case "DeleteVSwitch":
					deleteOrder = append(deleteOrder, "vswitch")
					return response(http.StatusOK, `{}`)
				case "DeleteVpc":
					if len(deleteOrder) == 0 || deleteOrder[len(deleteOrder)-1] != "vpc" {
						deleteOrder = append(deleteOrder, "vpc")
					}
					vpcDeleteAttempts++
					if vpcDeleteAttempts == 1 {
						return response(http.StatusBadRequest, `{"Code":"IncorrectVpcStatus","Message":"vpc still pending"}`)
					}
					return response(http.StatusOK, `{}`)
				}
				return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
			})
			reply := callTool(t, plugin, "create_server", args, "oc_cleanup_fixture", json.RawMessage(websiteCreatePreview), nil)
			if !reply.IsError || reply.Code() != "ops_upstream_rejected" {
				t.Fatalf("create reply = %s", reply.Content)
			}
			contains(t, reply.Content, `"notCreated":true`)
			contains(t, reply.Content, `"stage":"AuthorizeSecurityGroup"`)
			contains(t, reply.Content, `"upstreamCode":"InvalidParam.SourceCidrIp"`)
			contains(t, reply.Content, `"upstreamMessage":"bad rule"`)
			if !reuse && (vpcPolls < 2 || !vswitchWaitSeen) {
				t.Fatalf("waits did not run before failure: vpcPolls=%d vswitchWaitSeen=%v", vpcPolls, vswitchWaitSeen)
			}
			want := []string{"security_group", "vswitch", "vpc"}
			if reuse {
				want = []string{"security_group", "vswitch"}
				if vpcDeleteAttempts != 0 {
					t.Fatalf("reused VPC was deleted %d times", vpcDeleteAttempts)
				}
			} else if vpcDeleteAttempts < 2 {
				t.Fatalf("DeleteVpc attempts = %d, want a retry after IncorrectVpcStatus", vpcDeleteAttempts)
			}
			if !slices.Equal(deleteOrder, want) {
				t.Fatalf("cleanup order = %v, want %v", deleteOrder, want)
			}
			if switchGonePolls < 2 {
				t.Fatalf("cleanup did not wait for the VSwitch to disappear: polls=%d", switchGonePolls)
			}
		})
	}
}

// Website security group readback ignores the default egress rule and waits
// for ingress rules to become visible.
func TestAliyunWebsiteIgnoresEgressAndWaitsForRuleReadback(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	var ingressReads int
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		response := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		form := req.PostForm
		switch form.Get("Action") {
		case "DescribeVpcs":
			if form.Get("VpcId") == "vpc-existing" {
				return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
			}
			return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
		case "DescribeVSwitches":
			if form.Get("VpcId") == "vpc-existing" && form.Get("VSwitchId") == "" {
				return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-existing","VpcId":"vpc-existing","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":"Available"}]}}`)
			}
			return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
		case "DescribeSecurityGroups":
			return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
		case "CreateSecurityGroup":
			return response(http.StatusOK, `{"SecurityGroupId":"sg-existing"}`)
		case "ModifySecurityGroupPolicy":
			return response(http.StatusOK, `{}`)
		case "AuthorizeSecurityGroup":
			return response(http.StatusOK, `{}`)
		case "DescribeSecurityGroupAttribute":
			if form.Get("Direction") != "ingress" {
				return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"egress","IpProtocol":"ALL","PortRange":"-1/-1","Policy":"Accept","DestinationCidrBlock":"0.0.0.0/0"}]}}`)
			}
			ingressReads++
			if ingressReads == 1 {
				return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[]}}`)
			}
			return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"}]}}`)
		case "RunInstances":
			if form.Get("DryRun") == "true" {
				return response(http.StatusBadRequest, `{"Code":"DryRunOperation"}`)
			}
			return response(http.StatusOK, `{"InstanceIdSets":{"InstanceIdSet":["i-fixture"]}}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
	})
	requireResult(t, callTool(t, plugin, "create_server", args, "oc_website_fixture", json.RawMessage(websiteCreatePreview), nil))
	if ingressReads < 2 {
		t.Fatalf("ingress rule readback polls = %d, want at least 2", ingressReads)
	}
}

// A create failure keeps the upstream code and failing stage readable while
// keeping credential values out of the reply.
func TestAliyunCreateErrorReportsUpstreamCodeStageAndRedactsSecrets(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		response := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		form := req.PostForm
		switch form.Get("Action") {
		case "DescribeVpcs":
			return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
		case "DescribeVSwitches":
			if form.Get("VpcId") == "vpc-existing" && form.Get("VSwitchId") == "" {
				return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-existing","VpcId":"vpc-existing","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":"Available"}]}}`)
			}
			return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
		case "DescribeSecurityGroups":
			return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
		case "CreateSecurityGroup":
			return response(http.StatusBadRequest, `{"Code":"IdempotentParameterMismatch","Message":"client token reused for fixture-id fake"}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
	})
	reply := callTool(t, plugin, "create_server", args, "oc_error_fixture", json.RawMessage(websiteCreatePreview), nil)
	if !reply.IsError || reply.Code() != "ops_upstream_rejected" {
		t.Fatalf("create reply = %s", reply.Content)
	}
	for _, want := range []string{
		`"notCreated":true`,
		`"stage":"CreateSecurityGroup"`,
		`"upstreamCode":"IdempotentParameterMismatch"`,
		`"upstreamStatus":400`,
		`"upstreamMessage":"client token reused for [已隐藏] [已隐藏]"`,
	} {
		contains(t, reply.Content, want)
	}
	raw := string(reply.Raw)
	if !strings.Contains(raw, "Tool execution failed: ops_upstream_rejected (CreateSecurityGroup: IdempotentParameterMismatch)") {
		t.Fatalf("readable error text missing: %s", raw)
	}
	for _, secret := range []string{"fixture-id", "fake"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("reply leaked %q: %s", secret, raw)
		}
	}
}

// Cleanup still runs on a fresh finite context after the parent call is
// cancelled, instead of skipping every created resource.
func TestAliyunCleanupRunsAfterParentCancel(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var failed bool
	var order []string
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		response := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		form := req.PostForm
		switch form.Get("Action") {
		case "DescribeVpcs":
			if form.Get("VpcId") == "vpc-cancel" {
				if failed {
					return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
				}
				return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-cancel","Status":"Available"}]}}`)
			}
			return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
		case "CreateVpc":
			return response(http.StatusOK, `{"VpcId":"vpc-cancel"}`)
		case "DescribeVSwitches":
			if form.Get("VSwitchId") == "vsw-cancel" {
				if failed {
					return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
				}
				return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-cancel","Status":"Available"}]}}`)
			}
			return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
		case "CreateVSwitch":
			return response(http.StatusOK, `{"VSwitchId":"vsw-cancel"}`)
		case "DescribeSecurityGroups":
			return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
		case "CreateSecurityGroup":
			return response(http.StatusOK, `{"SecurityGroupId":"sg-cancel"}`)
		case "ModifySecurityGroupPolicy":
			return response(http.StatusOK, `{}`)
		case "AuthorizeSecurityGroup":
			failed = true
			cancel()
			return response(http.StatusBadRequest, `{"Code":"InvalidParameter","Message":"authorize rejected"}`)
		case "DeleteSecurityGroup":
			order = append(order, "security_group")
			return response(http.StatusOK, `{}`)
		case "DeleteVSwitch":
			order = append(order, "vswitch")
			return response(http.StatusOK, `{}`)
		case "DeleteVpc":
			order = append(order, "vpc")
			return response(http.StatusOK, `{}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
	})
	reply := callToolContext(t, ctx, plugin, "create_server", args, "oc_cancel_fixture", json.RawMessage(websiteCreatePreview), nil)
	requireCode(t, reply, "ops_upstream_rejected")
	want := []string{"security_group", "vswitch", "vpc"}
	if !slices.Equal(order, want) {
		t.Fatalf("cleanup after cancel = %v, want %v", order, want)
	}
	if strings.Contains(string(reply.Content), "cleanupRemaining") {
		t.Fatalf("completed cleanup reported remaining resources: %s", reply.Content)
	}
}

// A credential error while polling for a new VPC is returned immediately and
// the incomplete cleanup keeps the resource id and error.
func TestAliyunCreateWaitKeepsCredentialError(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	var deleteVpcCalls int
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		response := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		form := req.PostForm
		switch form.Get("Action") {
		case "DescribeVpcs":
			if form.Get("VpcId") == "vpc-denied" {
				return response(http.StatusNotFound, `{"Code":"InvalidAccessKeyId.NotFound","Message":"invalid key"}`)
			}
			return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
		case "CreateVpc":
			return response(http.StatusOK, `{"VpcId":"vpc-denied"}`)
		case "DeleteVpc":
			deleteVpcCalls++
			return response(http.StatusNotFound, `{"Code":"InvalidAccessKeyId.NotFound","Message":"invalid key"}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
	})
	reply := callTool(t, plugin, "create_server", args, "oc_denied_fixture", json.RawMessage(websiteCreatePreview), nil)
	requireCode(t, reply, "credential_rejected")
	for _, want := range []string{
		`"stage":"DescribeVpcs"`,
		`"upstreamCode":"InvalidAccessKeyId.NotFound"`,
		`"upstreamStatus":404`,
		`"cleanupRemaining":["vpc vpc-denied: InvalidAccessKeyId.NotFound at DeleteVpc"]`,
	} {
		contains(t, reply.Content, want)
	}
	if deleteVpcCalls != 1 {
		t.Fatalf("DeleteVpc calls = %d, want 1", deleteVpcCalls)
	}
}

// A temporary NotFound from Delete is confirmed by Describe; if the same
// resource is still listed, delete is retried in the remaining cleanup time.
func TestAliyunCleanupRetriesAfterTemporaryNotFound(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	t.Run("vswitch", func(t *testing.T) {
		var failed bool
		var deleteCalls int
		plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
			response := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			form := req.PostForm
			switch form.Get("Action") {
			case "DescribeVpcs":
				return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
			case "DescribeVSwitches":
				if form.Get("VSwitchId") == "vsw-temp" {
					if !failed {
						return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-temp","Status":"Available"}]}}`)
					}
					if deleteCalls < 2 {
						return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-temp","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
				}
				return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
			case "CreateVSwitch":
				return response(http.StatusOK, `{"VSwitchId":"vsw-temp"}`)
			case "DescribeSecurityGroups":
				return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
			case "CreateSecurityGroup":
				return response(http.StatusOK, `{"SecurityGroupId":"sg-temp"}`)
			case "ModifySecurityGroupPolicy":
				return response(http.StatusOK, `{}`)
			case "AuthorizeSecurityGroup":
				failed = true
				return response(http.StatusBadRequest, `{"Code":"InvalidParameter","Message":"boom"}`)
			case "DeleteSecurityGroup":
				return response(http.StatusOK, `{}`)
			case "DeleteVSwitch":
				deleteCalls++
				if deleteCalls == 1 {
					return response(http.StatusNotFound, `{"Code":"InvalidVSwitchId.NotFound","Message":"temporary"}`)
				}
				return response(http.StatusOK, `{}`)
			}
			return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
		})
		reply := callTool(t, plugin, "create_server", args, "oc_temp_vsw", json.RawMessage(websiteCreatePreview), nil)
		requireCode(t, reply, "ops_upstream_rejected")
		contains(t, reply.Content, `"stage":"AuthorizeSecurityGroup"`)
		if deleteCalls != 2 {
			t.Fatalf("DeleteVSwitch calls = %d, want 2", deleteCalls)
		}
		if strings.Contains(string(reply.Content), "cleanupRemaining") {
			t.Fatalf("cleanup left resources behind: %s", reply.Content)
		}
	})
	t.Run("vpc", func(t *testing.T) {
		var failed bool
		var deleteCalls int
		plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
			response := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			form := req.PostForm
			switch form.Get("Action") {
			case "DescribeVpcs":
				if form.Get("VpcId") == "vpc-temp" {
					if !failed {
						return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-temp","Status":"Available"}]}}`)
					}
					if deleteCalls < 2 {
						return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-temp","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
				}
				return response(http.StatusOK, `{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
			case "CreateVpc":
				return response(http.StatusOK, `{"VpcId":"vpc-temp"}`)
			case "DescribeVSwitches":
				return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
			case "CreateVSwitch":
				failed = true
				return response(http.StatusBadRequest, `{"Code":"InvalidParameter","Message":"no switch"}`)
			case "DeleteVpc":
				deleteCalls++
				if deleteCalls == 1 {
					return response(http.StatusNotFound, `{"Code":"InvalidVpcId.NotFound","Message":"temporary"}`)
				}
				return response(http.StatusOK, `{}`)
			}
			return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
		})
		reply := callTool(t, plugin, "create_server", args, "oc_temp_vpc", json.RawMessage(websiteCreatePreview), nil)
		requireCode(t, reply, "ops_upstream_rejected")
		contains(t, reply.Content, `"stage":"CreateVSwitch"`)
		contains(t, reply.Content, `"upstreamCode":"InvalidParameter"`)
		if deleteCalls != 2 {
			t.Fatalf("DeleteVpc calls = %d, want 2", deleteCalls)
		}
		if strings.Contains(string(reply.Content), "cleanupRemaining") {
			t.Fatalf("cleanup left resources behind: %s", reply.Content)
		}
	})
}

// Processing token codes in any spelling leave the create outcome unknown,
// with no notCreated flag and no network cleanup.
func TestAliyunCreateMissingProcessingTokenIsNotRejected(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	for _, code := range []string{"TOKEN_PROCESSING", "TokenProcessing", "token_processing"} {
		t.Run(code, func(t *testing.T) {
			var cleanupCalled bool
			plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
				response := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if err := req.ParseForm(); err != nil {
					return nil, err
				}
				form := req.PostForm
				switch form.Get("Action") {
				case "DescribeVpcs":
					return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
				case "DescribeVSwitches":
					if form.Get("VpcId") == "vpc-existing" && form.Get("VSwitchId") == "" {
						return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-existing","VpcId":"vpc-existing","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
				case "DescribeSecurityGroups":
					return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
				case "CreateSecurityGroup":
					return response(http.StatusOK, `{"SecurityGroupId":"sg-existing"}`)
				case "ModifySecurityGroupPolicy":
					return response(http.StatusOK, `{}`)
				case "AuthorizeSecurityGroup":
					return response(http.StatusOK, `{}`)
				case "DescribeSecurityGroupAttribute":
					return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"}]}}`)
				case "RunInstances":
					if form.Get("DryRun") == "true" {
						return response(http.StatusBadRequest, `{"Code":"DryRunOperation"}`)
					}
					return response(http.StatusConflict, fmt.Sprintf(`{"Code":%q,"Message":"still processing"}`, code))
				case "DeleteSecurityGroup", "DeleteVSwitch", "DeleteVpc":
					cleanupCalled = true
					return response(http.StatusOK, `{}`)
				}
				return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
			})
			reply := callTool(t, plugin, "create_server", args, "oc_processing_fixture", json.RawMessage(websiteCreatePreview), nil)
			requireCode(t, reply, "ops_outcome_unknown")
			if cleanupCalled {
				t.Fatal("processing token triggered network cleanup")
			}
			if strings.Contains(string(reply.Content), "notCreated") {
				t.Fatalf("processing token claimed notCreated: %s", reply.Content)
			}
			for _, want := range []string{
				`"stage":"RunInstances"`,
				fmt.Sprintf(`"upstreamCode":%q`, code),
				`"upstreamStatus":409`,
			} {
				contains(t, reply.Content, want)
			}
		})
	}
}

// DryRun and formal RunInstances keep their ClientTokens within 64 bytes while
// the original call id remains on tags for reconciliation.
func TestAliyunCreateTokensFitLengthLimit(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	for _, tc := range []struct {
		name, callID string
		short        bool
	}{
		{"dry run boundary", strings.Repeat("a", 61), true},
		{"formal request over limit", strings.Repeat("b", 65), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runToken, runTag, dryToken string
			plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
				response := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if err := req.ParseForm(); err != nil {
					return nil, err
				}
				form := req.PostForm
				if token := form.Get("ClientToken"); token != "" && len(token) > 64 {
					return response(http.StatusBadRequest, `{"Code":"InvalidClientToken.ValueNotSupported","Message":"client token too long"}`)
				}
				switch form.Get("Action") {
				case "DescribeVpcs":
					return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
				case "DescribeVSwitches":
					if form.Get("VpcId") == "vpc-existing" && form.Get("VSwitchId") == "" {
						return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-existing","VpcId":"vpc-existing","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":"Available"}]}}`)
					}
					return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
				case "DescribeSecurityGroups":
					return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
				case "CreateSecurityGroup":
					return response(http.StatusOK, `{"SecurityGroupId":"sg-existing"}`)
				case "ModifySecurityGroupPolicy":
					return response(http.StatusOK, `{}`)
				case "AuthorizeSecurityGroup":
					return response(http.StatusOK, `{}`)
				case "DescribeSecurityGroupAttribute":
					return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"}]}}`)
				case "RunInstances":
					if form.Get("DryRun") == "true" {
						dryToken = form.Get("ClientToken")
						return response(http.StatusBadRequest, `{"Code":"DryRunOperation"}`)
					}
					runToken, runTag = form.Get("ClientToken"), form.Get("Tag.1.Value")
					return response(http.StatusOK, `{"InstanceIdSets":{"InstanceIdSet":["i-fixture"]}}`)
				}
				return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
			})
			requireResult(t, callTool(t, plugin, "create_server", args, tc.callID, json.RawMessage(websiteCreatePreview), nil))
			if dryToken == "" || len(dryToken) > 64 {
				t.Fatalf("DryRun ClientToken = %q", dryToken)
			}
			if len(runToken) == 0 || len(runToken) > 64 {
				t.Fatalf("RunInstances ClientToken = %q", runToken)
			}
			if runTag != tc.callID {
				t.Fatalf("RunInstances Tag.1.Value = %q, want the original call id", runTag)
			}
			if tc.short && runToken != tc.callID {
				t.Fatalf("short call id token changed: %q", runToken)
			}
			if !tc.short && (runToken == tc.callID || len(runToken) != 64) {
				t.Fatalf("overlong call id token = %q", runToken)
			}
		})
	}
}

// A failure after the instance exists stays outcome-unknown, keeps known
// resources and reports the real upstream error instead of a synthetic 502.
func TestAliyunCreatePartialFailureKeepsOutcomeUnknownAndRealUpstream(t *testing.T) {
	const args = `{"region":"us-west-1","instanceType":"ecs.e-c1m2.large","image":"ubuntu-fixture","diskGiB":40}`
	eipPreview := strings.Replace(websiteCreatePreview, `"publicIp":"ephemeral"`, `"publicIp":"eip"`, 1)
	if eipPreview == websiteCreatePreview {
		t.Fatal("EIP preview fixture was not updated")
	}
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		response := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		form := req.PostForm
		switch form.Get("Action") {
		case "DescribeVpcs":
			return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-existing","Status":"Available"}]}}`)
		case "DescribeVSwitches":
			if form.Get("VpcId") == "vpc-existing" && form.Get("VSwitchId") == "" {
				return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-existing","VpcId":"vpc-existing","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":"Available"}]}}`)
			}
			return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
		case "DescribeSecurityGroups":
			return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
		case "CreateSecurityGroup":
			return response(http.StatusOK, `{"SecurityGroupId":"sg-partial"}`)
		case "ModifySecurityGroupPolicy":
			return response(http.StatusOK, `{}`)
		case "AuthorizeSecurityGroup":
			return response(http.StatusOK, `{}`)
		case "DescribeSecurityGroupAttribute":
			return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"}]}}`)
		case "RunInstances":
			if form.Get("DryRun") == "true" {
				return response(http.StatusBadRequest, `{"Code":"DryRunOperation"}`)
			}
			return response(http.StatusOK, `{"InstanceIdSets":{"InstanceIdSet":["i-partial"]}}`)
		case "DescribeEipAddresses":
			return response(http.StatusOK, `{"TotalCount":0,"EipAddresses":{"EipAddress":[]}}`)
		case "AllocateEipAddress":
			return response(http.StatusForbidden, `{"Code":"AccessDenied","Message":"denied for fixture-id fake"}`)
		}
		return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
	})
	reply := callTool(t, plugin, "create_server", args, "oc_partial_fixture", json.RawMessage(eipPreview), nil)
	requireCode(t, reply, "ops_outcome_unknown")
	for _, want := range []string{
		`"instanceId":"i-partial"`,
		`"region":"us-west-1"`,
		`{"kind":"server","id":"i-partial"}`,
		`{"kind":"security_group","id":"sg-partial"}`,
		`"stage":"AllocateEipAddress"`,
		`"upstreamCode":"AccessDenied"`,
		`"upstreamStatus":403`,
		`"upstreamMessage":"denied for [已隐藏] [已隐藏]"`,
	} {
		contains(t, reply.Content, want)
	}
	if strings.Contains(string(reply.Content), "notCreated") {
		t.Fatalf("partial failure claimed notCreated: %s", reply.Content)
	}
	if strings.Contains(string(reply.Content), `"upstreamStatus":502`) {
		t.Fatalf("partial failure reported synthetic status 502: %s", reply.Content)
	}
	raw := string(reply.Raw)
	for _, secret := range []string{"fixture-id", "fake"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("reply leaked %q: %s", secret, raw)
		}
	}
}

// SSH sources reach the security group normalized, and what a preview froze
// cannot be changed by the create that follows it.
func TestAliyunSSHSources(t *testing.T) {
	var runs int
	var rules url.Values
	var upstreamCalls int
	plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
		upstreamCalls++
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
		body := ""
		switch req.PostForm.Get("Action") {
		case "DescribePrice":
			body = `{"PriceInfo":{"Price":{"TradePrice":0.05,"Currency":"CNY","DetailInfos":{"DetailInfo":[{"Resource":"instanceType","TradePrice":0.03},{"Resource":"systemDisk","TradePrice":0.02}]}}}}`
		case "DescribeVSwitches":
			body = `{"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-fixture","VpcId":"vpc-fixture","ZoneId":"cn-hangzhou-h"}]}}`
		case "DescribeSecurityGroups":
			body = `{"SecurityGroups":{"SecurityGroup":[]}}`
		case "CreateSecurityGroup":
			body = `{"SecurityGroupId":"sg-fixture"}`
		case "AuthorizeSecurityGroup":
			rules, body = req.PostForm, `{}`
		case "RunInstances":
			if req.PostForm.Get("DryRun") == "true" {
				return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"Code":"DryRunOperation"}`))}, nil
			}
			runs++
			body = `{"InstanceIdSets":{"InstanceIdSet":["i-fixture"]}}`
		default:
			return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", req.PostForm.Get("Action"))
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	const base = `{"region":"cn-hangzhou","zone":"cn-hangzhou-h","instanceType":"ecs.fixture","image":"ubuntu","diskGiB":40`
	with := func(extra, sources string) string {
		if sources != "" {
			extra += `,"sshCidrs":` + sources
		}
		return base + extra + "}"
	}
	const sources = `["203.0.113.9/24","2001:db8::1/48","203.0.113.0/24"]`
	requireRules := func() {
		t.Helper()
		want := map[string]string{
			"Permissions.1.Ipv6SourceCidrIp": "2001:db8::/48", "Permissions.1.SourceCidrIp": "",
			"Permissions.2.SourceCidrIp": "203.0.113.0/24", "Permissions.2.Ipv6SourceCidrIp": "",
			"Permissions.2.PortRange": "22/22", "Permissions.3.PortRange": "",
		}
		for field, value := range want {
			if rules.Get(field) != value {
				t.Fatalf("%s = %q, want %q", field, rules.Get(field), value)
			}
		}
		rules = nil
	}

	// A public IP option makes the quote a server quote; without it the older
	// quote with only an image and a zone is written.
	for _, extra := range []string{"", `,"publicIp":"none"`} {
		preview := requireResult(t, callTool(t, plugin, "quote_server", with(extra, sources), "oc_ssh", nil, nil))
		contains(t, preview, `"sshCidrs":["2001:db8::/48","203.0.113.0/24"]`)
		contains(t, preview, `{"zh":"允许 SSH 登录的来源：2001:db8::/48, 203.0.113.0/24","en":"SSH allowed from: 2001:db8::/48, 203.0.113.0/24"}`)
		before, callsBefore := runs, upstreamCalls
		requireCode(t, callTool(t, plugin, "create_server", with(extra, `["198.51.100.0/24"]`), "oc_ssh", preview, nil), "ops_preview_stale")
		requireCode(t, callTool(t, plugin, "create_server", with(extra, `[]`), "oc_ssh", preview, nil), "ops_preview_stale")
		if runs != before || upstreamCalls != callsBefore || rules != nil {
			t.Fatal("changed SSH sources reached Alibaba Cloud")
		}
		requireResult(t, callTool(t, plugin, "create_server", with(extra, sources), "oc_ssh", preview, nil))
		requireRules()
	}

	// The hosted service quotes without sources and adds them when it creates.
	preview := requireResult(t, callTool(t, plugin, "quote_server", with("", ""), "oc_hosted", nil, nil))
	if strings.Contains(string(preview), "sshCidrs") || strings.Contains(string(preview), "SSH allowed from") {
		t.Fatalf("quote without SSH sources names them: %s", preview)
	}
	requireCode(t, callTool(t, plugin, "create_server", with("", ""), "oc_hosted", preview, nil), "mcp_input_invalid")
	requireCode(t, callTool(t, plugin, "create_server", with("", `[]`), "oc_hosted", preview, nil), "mcp_input_invalid")
	requireResult(t, callTool(t, plugin, "create_server", with("", sources), "oc_hosted", preview, nil))
	requireRules()

	const network = `{"region":"cn-hangzhou","zone":"cn-hangzhou-h","instanceType":"ecs.fixture"`
	requireCode(t, callTool(t, plugin, "ensure_network", network+"}", "oc_network", nil, nil), "mcp_input_invalid")
	for _, invalid := range []string{
		`["0.0.0.0/0"]`, `["::/0"]`, `["203.0.113.1"]`,
		`["0.0.0.0/1","128.0.0.0/1"]`,
		`["::/1","8000::/1"]`,
		`["::ffff:0.0.0.0/97","::ffff:128.0.0.0/97"]`,
		`["::ffff:203.0.113.10/128"]`,
	} {
		for tool, args := range map[string]string{
			"quote_server":           with("", invalid),
			"create_server":          with("", invalid),
			"ensure_network":         network + `,"sshCidrs":` + invalid + "}",
			"preview_ensure_network": network + `,"sshCidrs":` + invalid + "}",
		} {
			requireCode(t, callTool(t, plugin, tool, args, "oc_invalid", preview, nil), "mcp_input_invalid")
		}
	}
	if rules != nil {
		t.Fatal("refused SSH sources reached Alibaba Cloud")
	}

	previewNetworkArgs := network + `,"sshCidrs":` + sources + "}"
	previewCalls := upstreamCalls
	networkPreview := requireResult(t, callTool(t, plugin, "preview_ensure_network", previewNetworkArgs, "", nil, nil))
	contains(t, networkPreview, `"zh":"准备网络（放开 SSH 22 端口）"`)
	contains(t, networkPreview, `"en":"Prepare network (open SSH port 22)"`)
	contains(t, networkPreview, `{"zh":"cn-hangzhou · cn-hangzhou-h · ecs.fixture","en":"cn-hangzhou · cn-hangzhou-h · ecs.fixture"}`)
	contains(t, networkPreview, `{"zh":"允许 SSH 登录的来源：2001:db8::/48, 203.0.113.0/24","en":"SSH allowed from: 2001:db8::/48, 203.0.113.0/24"}`)
	contains(t, networkPreview, `缺少默认交换机或可复用安全组时，可能新建专有网络、交换机与安全组`)
	contains(t, networkPreview, `If no default vSwitch or reusable security group exists`)
	contains(t, networkPreview, `"hashFields":["cn-hangzhou","cn-hangzhou-h","ecs.fixture",["2001:db8::/48","203.0.113.0/24"]]`)
	noZonePreview := requireResult(t, callTool(t, plugin, "preview_ensure_network", `{"region":"cn-hangzhou","instanceType":"ecs.fixture","sshCidrs":`+sources+`}`, "", nil, nil))
	contains(t, noZonePreview, `{"zh":"cn-hangzhou · ecs.fixture","en":"cn-hangzhou · ecs.fixture"}`)
	if upstreamCalls != previewCalls {
		t.Fatal("preview_ensure_network called Alibaba Cloud")
	}
	for _, tc := range []struct{ name, args, code string }{
		{"missing sources", network + "}", "mcp_input_invalid"},
		{"empty sources", network + `,"sshCidrs":[]}`, "mcp_input_invalid"},
		{"missing region", `{"instanceType":"ecs.fixture","sshCidrs":` + sources + `}`, "mcp_input_invalid"},
		{"invalid region", `{"region":"CN Hangzhou","instanceType":"ecs.fixture","sshCidrs":` + sources + `}`, "mcp_input_invalid"},
		{"missing instance type", `{"region":"cn-hangzhou","sshCidrs":` + sources + `}`, "mcp_input_invalid"},
	} {
		requireCode(t, callTool(t, plugin, "preview_ensure_network", tc.args, "", nil, nil), tc.code)
	}
	callsBeforeStale := upstreamCalls
	requireCode(t, callTool(t, plugin, "ensure_network", network+`,"sshCidrs":["198.51.100.0/24"]}`, "oc_network_preview", networkPreview, nil), "ops_preview_stale")
	if upstreamCalls != callsBeforeStale || rules != nil {
		t.Fatal("changed network SSH sources reached Alibaba Cloud")
	}
	networkReceipt := requireResult(t, callTool(t, plugin, "ensure_network", previewNetworkArgs, "oc_network_preview", networkPreview, nil))
	contains(t, networkReceipt, `"SecurityGroupID":"sg-fixture"`)
	if rules == nil || rules.Get("Permissions.1.Ipv6SourceCidrIp") != "2001:db8::/48" || rules.Get("Permissions.2.SourceCidrIp") != "203.0.113.0/24" {
		t.Fatalf("approved network rules = %v", rules)
	}
	rules = nil

	t.Run("website ssh sources", func(t *testing.T) {
		var runs int
		var rules []url.Values
		var groupCreated bool
		var permissions string
		plugin := newFixturePlugin(t, func(req *http.Request) (*http.Response, error) {
			response := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if req.URL.Hostname() == "api.cloudflare.com" {
				if req.Method != http.MethodGet || req.URL.Path != "/client/v4/ips" || req.Header.Get("Authorization") != "" {
					return nil, fmt.Errorf("unexpected Cloudflare network source request")
				}
				return response(http.StatusOK, `{"success":true,"result":{"ipv4_cidrs":["173.245.48.0/20","103.21.244.0/22"],"ipv6_cidrs":["2400:cb00::/32"],"etag":"fixture"}}`)
			}
			if err := req.ParseForm(); err != nil {
				return nil, err
			}
			form := req.PostForm
			switch form.Get("Action") {
			case "DescribePrice":
				return response(http.StatusOK, `{"PriceInfo":{"Price":{"TradePrice":0.05,"Currency":"CNY","DetailInfos":{"DetailInfo":[{"Resource":"instanceType","TradePrice":0.03},{"Resource":"systemDisk","TradePrice":0.02}]}}}}`)
			case "DescribeVpcs":
				return response(http.StatusOK, `{"TotalCount":1,"Vpcs":{"Vpc":[{"VpcId":"vpc-website","Status":"Available"}]}}`)
			case "DescribeVSwitches":
				if form.Get("VpcId") == "vpc-website" && form.Get("VSwitchId") == "" {
					return response(http.StatusOK, `{"TotalCount":1,"VSwitches":{"VSwitch":[{"VSwitchId":"vsw-website","VpcId":"vpc-website","ZoneId":"us-west-1b","CidrBlock":"192.168.0.0/24","Status":"Available"}]}}`)
				}
				return response(http.StatusOK, `{"TotalCount":0,"VSwitches":{"VSwitch":[]}}`)
			case "DescribeSecurityGroups":
				if groupCreated {
					return response(http.StatusOK, `{"TotalCount":1,"SecurityGroups":{"SecurityGroup":[{"SecurityGroupId":"sg-website","SecurityGroupName":"kite-servers-cf-https","Tags":{"Tag":[{"TagKey":"kite-managed","TagValue":"1"},{"TagKey":"kite-profile","TagValue":"cloudflare-https"},{"TagKey":"kite-call","TagValue":"oc_website_ssh"}]}}]}}`)
				}
				return response(http.StatusOK, `{"TotalCount":0,"SecurityGroups":{"SecurityGroup":[]}}`)
			case "CreateSecurityGroup":
				groupCreated = true
				permissions = ""
				return response(http.StatusOK, `{"SecurityGroupId":"sg-website"}`)
			case "ModifySecurityGroupPolicy":
				return response(http.StatusOK, `{}`)
			case "AuthorizeSecurityGroup":
				rules = append(rules, form)
				var rows []map[string]string
				for i := 1; ; i++ {
					prefix := fmt.Sprintf("Permissions.%d.", i)
					port := form.Get(prefix + "PortRange")
					if port == "" {
						break
					}
					row := map[string]string{"Direction": "ingress", "IpProtocol": "TCP", "PortRange": port, "Policy": "Accept"}
					if cidr := form.Get(prefix + "SourceCidrIp"); cidr != "" {
						row["SourceCidrIp"] = cidr
					}
					if cidr := form.Get(prefix + "Ipv6SourceCidrIp"); cidr != "" {
						row["Ipv6SourceCidrIp"] = cidr
					}
					rows = append(rows, row)
				}
				raw, _ := json.Marshal(rows)
				permissions = string(raw)
				return response(http.StatusOK, `{}`)
			case "DescribeSecurityGroupAttribute":
				if permissions == "" {
					permissions = `[{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"173.245.48.0/20"},{"Direction":"ingress","IpProtocol":"TCP","PortRange":"22/22","Policy":"Accept","Ipv6SourceCidrIp":"2001:db8::/48"},{"Direction":"ingress","IpProtocol":"TCP","PortRange":"443/443","Policy":"Accept","SourceCidrIp":"103.21.244.0/22"},{"Direction":"ingress","IpProtocol":"TCP","PortRange":"22/22","Policy":"Accept","SourceCidrIp":"203.0.113.0/24"}]`
				}
				return response(http.StatusOK, `{"InnerAccessPolicy":"Drop","Permissions":{"Permission":`+permissions+`}}`)
			case "RunInstances":
				if form.Get("DryRun") == "true" {
					return response(http.StatusBadRequest, `{"Code":"DryRunOperation"}`)
				}
				runs++
				return response(http.StatusOK, `{"InstanceIdSets":{"InstanceIdSet":["i-fixture"]}}`)
			}
			return nil, fmt.Errorf("unexpected Alibaba Cloud action %q", form.Get("Action"))
		})
		const websiteBase = `{"region":"us-west-1","zone":"us-west-1b","image":"ubuntu-fixture","instanceType":"ecs.e-c1m2.large","diskGiB":40,"ingress":"cloudflare-https"`
		const sources = `["203.0.113.9/24","2001:db8::1/48","203.0.113.0/24"]`
		websiteArgs := func(sources string) string {
			if sources == "" {
				return websiteBase + "}"
			}
			return websiteBase + `,"sshCidrs":` + sources + "}"
		}
		preview := requireResult(t, callTool(t, plugin, "quote_server", websiteArgs(sources), "oc_website_ssh", nil, nil))
		contains(t, preview, `"sshCidrs":["2001:db8::/48","203.0.113.0/24"]`)
		contains(t, preview, `{"zh":"允许 SSH 登录的来源：2001:db8::/48, 203.0.113.0/24","en":"SSH allowed from: 2001:db8::/48, 203.0.113.0/24"}`)
		contains(t, preview, `"zh":"开放 HTTPS（443）端口，仅限 Cloudflare 回源地址（共 2 个网段）。"`)
		contains(t, preview, `"en":"Open HTTPS (443) to Cloudflare origin-pull addresses only (2 ranges)."`)
		if strings.Contains(string(preview), "不开放 SSH") || strings.Contains(string(preview), "SSH (22) is not opened") {
			t.Fatalf("website quote with SSH sources says SSH is closed: %s", preview)
		}
		requireCode(t, callTool(t, plugin, "create_server", websiteArgs(`["198.51.100.0/24"]`), "oc_website_ssh", preview, nil), "ops_preview_stale")
		requireCode(t, callTool(t, plugin, "create_server", websiteArgs(`[]`), "oc_website_ssh", preview, nil), "ops_preview_stale")
		if runs != 0 || len(rules) != 0 {
			t.Fatal("changed website SSH sources reached Alibaba Cloud")
		}
		requireResult(t, callTool(t, plugin, "create_server", websiteArgs(""), "oc_website_ssh", preview, nil))
		if runs != 1 || len(rules) != 1 {
			t.Fatalf("website create without sshCidrs runs=%d rules=%d", runs, len(rules))
		}
		requireResult(t, callTool(t, plugin, "create_server", websiteArgs(`["203.0.113.0/24","203.0.113.9/24","2001:db8::1/48"]`), "oc_website_ssh", preview, nil))
		if runs != 2 || len(rules) != 1 {
			t.Fatalf("website create with equivalent sshCidrs runs=%d rules=%d", runs, len(rules))
		}
		want := map[string]string{
			"Permissions.1.PortRange": "22/22", "Permissions.1.Ipv6SourceCidrIp": "2001:db8::/48", "Permissions.1.SourceCidrIp": "",
			"Permissions.2.PortRange": "22/22", "Permissions.2.SourceCidrIp": "203.0.113.0/24", "Permissions.2.Ipv6SourceCidrIp": "",
			"Permissions.3.PortRange": "443/443", "Permissions.3.SourceCidrIp": "103.21.244.0/22",
			"Permissions.4.PortRange": "443/443", "Permissions.4.SourceCidrIp": "173.245.48.0/20",
			"Permissions.5.PortRange": "",
		}
		for field, value := range want {
			if rules[0].Get(field) != value {
				t.Fatalf("website %s = %q, want %q", field, rules[0].Get(field), value)
			}
		}
		noSSH := requireResult(t, callTool(t, plugin, "quote_server", websiteArgs(""), "oc_website_no_ssh", nil, nil))
		contains(t, noSSH, `"zh":"开放 HTTPS（443）端口，仅限 Cloudflare 回源地址（共 2 个网段）。"`)
		contains(t, noSSH, `"en":"Open HTTPS (443) to Cloudflare origin-pull addresses only (2 ranges)."`)
		contains(t, noSSH, `"zh":"不开放 SSH（22）端口。"`)
		contains(t, noSSH, `"en":"SSH (22) is not opened."`)
		requireCode(t, callTool(t, plugin, "create_server", websiteArgs(sources), "oc_website_no_ssh", noSSH, nil), "ops_preview_stale")
		if runs != 2 || len(rules) != 1 {
			t.Fatal("website create with unexpected SSH sources reached Alibaba Cloud")
		}
		requireResult(t, callTool(t, plugin, "create_server", websiteArgs(`[]`), "oc_website_no_ssh", noSSH, nil))
		if runs != 3 || len(rules) != 2 {
			t.Fatalf("website create with explicit empty sshCidrs runs=%d rules=%d", runs, len(rules))
		}
		for field, value := range map[string]string{
			"Permissions.1.PortRange": "443/443", "Permissions.1.SourceCidrIp": "103.21.244.0/22",
			"Permissions.2.PortRange": "443/443", "Permissions.2.SourceCidrIp": "173.245.48.0/20",
			"Permissions.3.PortRange": "",
		} {
			if rules[1].Get(field) != value {
				t.Fatalf("website no-SSH %s = %q, want %q", field, rules[1].Get(field), value)
			}
		}
	})
}
