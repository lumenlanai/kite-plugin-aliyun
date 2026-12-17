package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestAliyunCreateUsesApprovedQuote(t *testing.T) {
	price := "0.021258"
	var acquired, attached, released, bound, detached, failAllocation, missingBilling bool
	var runCount, dryCount, groupReads, groupDeletes, stoppedReads int
	var run url.Values
	releaseActions := []string{}
	var mutationStarted time.Time
	var checkBindWait bool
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
			return response(fmt.Sprintf(`{"PriceInfo":{"Price":{"TradePrice":0.05278,"Currency":"CNY","DetailInfos":{"DetailInfo":[{"Resource":"instanceType","TradePrice":%s},{"Resource":"systemDisk","TradePrice":0.02916}]}}}}`, compute))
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
			return response(`{"TotalCount":0,"Vpcs":{"Vpc":[]}}`)
		case "CreateVpc":
			if args.Get("Tag.2.Value") != "cloudflare-https" || args.Get("Tag.3.Key") != "kite-call" {
				return nil, fmt.Errorf("VPC missing ownership or call tags")
			}
			return response(`{"VpcId":"vpc-website"}`)
		case "DescribeVSwitches":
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

	frozen := requireResult(t, quote(args, "oc_stale", nil))
	contains(t, frozen, "0.0213")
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
	ingress := requireResult(t, callTool(t, plugin, "sync_ingress_profile", target, "oc_ingress", ingressPreview, nil))
	contains(t, ingress, `"securityGroupMatches":true`)

	start := requireResult(t, callTool(t, plugin, "preview_start_server", target, "", nil, nil))
	contains(t, start, "0.0240")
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
	missingTarget := requireResult(t, callTool(t, plugin, "reconcile", target, "oc_release", start, cleanup))
	contains(t, missingTarget, `"status":"unknown"`)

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
}

func TestAliyunAccountAndDNS(t *testing.T) {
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
