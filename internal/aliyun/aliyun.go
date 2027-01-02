package aliyun

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type aliyun struct {
	transport
	state *createState // set for one create_server call
}

type aliInstance struct {
	InstanceID, InstanceName, InstanceType, ImageID, RegionID, ZoneID, Status string
	InstanceChargeType, InternetChargeType                                    string
	SpotStrategy, SpotInterruptionBehavior                                    string
	SpotPriceLimit                                                            json.Number
	SpotDuration, InternetMaxBandwidthOut                                     *int
	DeletionProtection                                                        bool
	AutoReleaseTime                                                           string
	SecurityGroupIds                                                          struct{ SecurityGroupId []string }
	PublicIpAddress                                                           struct{ IpAddress []string }
	EipAddress                                                                struct{ AllocationId, IpAddress string }
	Tags                                                                      struct {
		Tag []struct{ TagKey, TagValue string }
	}
}

type aliInstances struct {
	TotalCount int
	Instances  struct{ Instance []aliInstance }
}

func (a aliyun) Call(ctx context.Context, cred *OpsCredential, tool string, args json.RawMessage, callID string) (json.RawMessage, error) {
	var in aliArgs
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if (tool == "preview_ensure_network" || tool == "ensure_network") && (in.Region == "" || in.InstanceType == "") {
		return nil, ErrInput
	}
	if in.Region == "" && (tool == "preview_start_server" || tool == "start_server" || tool == "check_ingress_profile" || tool == "preview_sync_ingress_profile" || tool == "sync_ingress_profile" || tool == "associate_eip" || tool == "preview_associate_eip") {
		if err := a.resolveStartRegion(ctx, cred, &in.cloudArgs); err != nil {
			return nil, err
		}
	}
	named := in.Region != "" // the caller chose the region
	if in.Region == "" {
		in.Region = "cn-hangzhou"
	}
	if !validRegion(in.Region) {
		return nil, ErrInput
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	params := url.Values{"RegionId": {in.Region}}
	switch tool {
	case "get_account", "get_billing":
		return a.billing(ctx, cred, tool == "get_billing")
	case "list_resources":
		if named || in.Kind == "region" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, regionReadTimeout)
			defer cancel()
		}
		return a.resources(ctx, cred, in.cloudArgs, named)
	case "list_network":
		return a.networkList(ctx, cred, in.Region)
	case "quote_server":
		if in.enhanced() || aliyunQuoteFrom(ctx) != nil {
			return a.enhancedQuote(ctx, cred, in, false)
		}
		return a.quote(ctx, cred, in.cloudArgs, false)
	case "preview_start_server":
		return a.previewStart(ctx, cred, in)
	case "check_ingress_profile", "preview_sync_ingress_profile", "sync_ingress_profile":
		return a.ingressProfile(ctx, cred, in, tool)
	case "preview_associate_eip", "associate_eip":
		return a.associateEIP(ctx, cred, in, tool, callID)
	case "preview_ensure_network":
		return ensureNetworkPreview(in)
	case "ensure_network":
		fields, err := ensureNetworkFields(in)
		if err != nil {
			return nil, err
		}
		if err := checkAliyunEffect(ctx, fields); err != nil {
			return nil, err
		}
		network, err := a.ensureNetwork(ctx, cred, in.cloudArgs, callID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(network)
	case "create_server":
		return a.create(ctx, cred, in, callID)
	case "preview_stop_server":
		return a.stopPreview(ctx, cred, in)
	case "stop_server", "start_server":
		if in.InstanceID == "" {
			return nil, ErrInput
		}
		params.Set("InstanceId", in.InstanceID)
		action := "StopInstance"
		if tool == "start_server" {
			action = "StartInstance"
		}
		result, err := a.rpcRaw(ctx, cred, "ecs", in.Region, action, params)
		if err != nil || tool != "start_server" || aliyunQuoteFrom(ctx) == nil {
			return result, err
		}
		return appendAliReceipt(result, "prices", aliyunQuoteFrom(ctx).Prices)
	case "preview_release_server":
		return a.releasePreview(ctx, cred, in)
	case "release_server":
		if in.InstanceID == "" || callID == "" {
			return nil, ErrInput
		}
		// The preview's region is the one the instance was seen in.
		if region := reconcileTarget(ctx).Region; region != "" {
			in.Region = region
		}
		instance, err := a.instance(ctx, cred, in.cloudArgs)
		// An empty read does not show the server is gone: the release is still
		// requested, and only Alibaba Cloud saying it does not exist counts.
		missing := errors.Is(err, ErrInstanceMissing)
		if err != nil && !missing {
			return nil, err
		}
		// Without the instance its system disk cannot be set to be kept.
		if missing && in.DeleteDisks != nil && !*in.DeleteDisks {
			return nil, errUncertainOutcome
		}
		if instance.DeletionProtection || strings.EqualFold(instance.InstanceChargeType, "PrePaid") {
			return nil, &UpstreamError{Status: http.StatusConflict, VendorCode: "server_release_blocked"}
		}
		disks, err := a.disks(ctx, cred, in.cloudArgs)
		if err != nil {
			return nil, err
		}
		if err := a.withinPreview(ctx, cred, in, instance, disks); err != nil {
			return nil, err
		}
		if in.DeleteDisks != nil && !missing {
			for _, disk := range disks {
				if disk.Type == "system" && disk.DeleteWithInstance != *in.DeleteDisks {
					if err := a.rpc(ctx, cred, "ecs", in.Region, "ModifyDiskAttribute", url.Values{
						"DiskId": {disk.DiskId}, "DeleteWithInstance": {strconv.FormatBool(*in.DeleteDisks)},
					}, nil); err != nil {
						return nil, err
					}
				}
			}
		}
		if in.ReleaseEIP != nil && *in.ReleaseEIP && !missing {
			expected := reconcileTarget(ctx).ReleaseEIPID
			if expected != instance.EipAddress.AllocationId {
				return nil, ErrAliyunPreviewStale
			}
			if expected != "" {
				if err := a.releaseEIP(ctx, cred, in.Region, expected, in.InstanceID, callID); err != nil {
					return nil, err
				}
			}
		}
		params.Set("InstanceId.1", in.InstanceID)
		params.Set("Force", "true")
		params.Set("ForceStop", "false")
		params.Set("ClientToken", clientToken(callID, "delete-instances"))
		result, err := a.rpcRaw(ctx, cred, "ecs", in.Region, "DeleteInstances", params)
		var vendor *UpstreamError
		if errors.As(err, &vendor) && (vendor.VendorCode == "InvalidInstanceId.NotFound" || vendor.VendorCode == "InvalidInstanceIds.NotFound") {
			return a.alreadyReleased(ctx, cred, in, callID)
		}
		if err == nil && missing {
			err = a.releaseRequestedEIP(ctx, cred, in, callID)
		}
		return result, err
	case "list_dns_records":
		if in.Domain == "" {
			return nil, ErrInput
		}
		page, err := nextPage(in.Cursor)
		if err != nil {
			return nil, err
		}
		return a.rpcRaw(ctx, cred, "alidns", "", "DescribeDomainRecords", url.Values{
			"DomainName": {in.Domain}, "PageSize": {"50"}, "PageNumber": {strconv.Itoa(page)},
		})
	default:
		return nil, ErrUnknownTool
	}
}

func (a aliyun) Reconcile(ctx context.Context, cred *OpsCredential, tool, callID string) (Outcome, error) {
	target := reconcileTarget(ctx)
	if tool != "create_server" && target.InstanceID != "" && target.Region != "" {
		instance, err := a.instance(ctx, cred, cloudArgs{Region: target.Region, InstanceID: target.InstanceID})
		if tool == "release_server" && errors.Is(err, ErrInstanceMissing) {
			gone, err := a.stayedMissing(ctx, cred, cloudArgs{Region: target.Region, InstanceID: target.InstanceID})
			if !gone {
				return Outcome{Status: "unknown"}, err
			}
			if err := a.cleanupReleasedGroups(ctx, cred, target); err != nil {
				return Outcome{Status: "unknown"}, err
			}
			return Outcome{Status: "succeeded"}, nil
		}
		if err == nil && (tool == "start_server" && instance.Status == "Running" || tool == "stop_server" && instance.Status == "Stopped") {
			return Outcome{Status: "succeeded"}, nil
		}
		return Outcome{Status: "unknown"}, err
	}
	regions := a.entry.Regions
	if target.Region != "" {
		regions = []string{target.Region}
	}
	// What a create that did not leave exactly one server is found to hold.
	var held createState
	for _, region := range regions {
		if tool == "ensure_network" {
			network, err := a.networkByCall(ctx, cred, region, callID)
			if err != nil {
				return Outcome{Status: "unknown"}, err
			}
			if network.SecurityGroupID != "" && network.SubnetID != "" {
				result, _ := json.Marshal(network)
				return Outcome{Status: "succeeded", Result: result}, nil
			}
			continue
		}
		if tool != "create_server" {
			return Outcome{}, ErrUnknownTool
		}
		var found aliInstances
		if err := a.rpc(ctx, cred, "ecs", region, "DescribeInstances", url.Values{
			"Tag.1.Key": {"kite-call"}, "Tag.1.Value": {callID}, "PageSize": {"10"},
		}, &found); err != nil {
			return Outcome{Status: "unknown"}, err
		}
		// A reply without the list is not a read that found nothing.
		if found.Instances.Instance == nil {
			return Outcome{Status: "unknown"}, errUncertainOutcome
		}
		if len(found.Instances.Instance) == 1 {
			id := found.Instances.Instance[0].InstanceID
			receipt := map[string]any{"instanceId": id, "region": region}
			var spec OpsServerSpec
			quote := aliyunQuoteFrom(ctx)
			if quote != nil {
				spec = quote.Spec
			}
			state := &createState{instanceID: id}
			state.add("server", id)
			// An unsettled create still reports what is known, so that it can be
			// released. An error would drop it; a later reconciliation adds the rest.
			unsettled := func() (Outcome, error) {
				a.addSystemDisk(ctx, cred, region, id, state)
				receipt["created"] = state.created
				result, _ := json.Marshal(receipt)
				return Outcome{Status: "unknown", Result: result}, nil
			}
			if target.NeedsEIP {
				if quote == nil || found.Instances.Instance[0].Status != "Running" {
					// The create may have allocated its address already.
					held, _ := a.eips(ctx, cred, region, url.Values{"Tag.1.Key": {"kite-call"}, "Tag.1.Value": {callID}})
					for _, address := range held {
						state.add("ip", address.AllocationId)
					}
					return unsettled()
				}
				address, err := a.allocateEIP(ctx, cred, spec, callID)
				if err != nil {
					return unsettled()
				}
				allocation := address.AllocationId
				state.add("ip", allocation)
				if address.InstanceId == "" && address.Status == "Available" {
					address, err = a.bindEIP(ctx, cred, region, allocation, id, callID)
					if err != nil {
						return unsettled()
					}
				}
				if address.InstanceId != id || address.Status != "InUse" || address.IpAddress == "" {
					return unsettled()
				}
				receipt["eipId"], receipt["publicIpAddress"] = address.AllocationId, address.IpAddress
			}
			if target.AutoRelease {
				if !a.reconcileCreated(ctx, cred, region, callID, spec, state, receipt) {
					return unsettled()
				}
				receipt["created"] = state.created
			}
			result, _ := json.Marshal(receipt)
			return Outcome{Status: "succeeded", Result: result}, nil
		}
		for _, instance := range found.Instances.Instance {
			held.add("server", instance.InstanceID)
			a.addSystemDisk(ctx, cred, region, instance.InstanceID, &held)
		}
		// An elastic IP outlives its server and is still billed.
		addresses, err := a.eips(ctx, cred, region, url.Values{"Tag.1.Key": {"kite-call"}, "Tag.1.Value": {callID}})
		if err == nil && addresses == nil {
			err = errUncertainOutcome
		}
		// Servers already found are still reported.
		if err != nil && len(found.Instances.Instance) == 0 {
			return Outcome{Status: "unknown"}, err
		}
		for _, address := range addresses {
			held.add("ip", address.AllocationId)
		}
	}
	if tool != "create_server" || len(regions) == 0 {
		return Outcome{Status: "unknown"}, nil
	}
	if len(held.created) == 0 {
		return Outcome{Status: "unknown", NotCreated: true}, nil
	}
	result, _ := json.Marshal(map[string]any{"created": held.created})
	return Outcome{Status: "unknown", Result: result}, nil
}

func (a aliyun) rpc(ctx context.Context, cred *OpsCredential, product, region, action string, parameters url.Values, dest any) error {
	raw, err := a.rpcRaw(ctx, cred, product, region, action, parameters)
	if err != nil {
		return err
	}
	if dest != nil && json.Unmarshal(raw, dest) != nil {
		return errUncertainOutcome
	}
	return nil
}

func (a aliyun) rpcRaw(ctx context.Context, cred *OpsCredential, product, region, action string, parameters url.Values) (json.RawMessage, error) {
	var host, version string
	switch product {
	case "ecs":
		host, version = "ecs."+region+".aliyuncs.com", "2014-05-26"
	case "vpc":
		host, version = "vpc."+region+".aliyuncs.com", "2016-04-28"
	case "bss":
		host, version = "business.aliyuncs.com", "2017-12-14"
	case "alidns":
		host, version = "alidns.aliyuncs.com", "2015-01-09"
	default:
		return nil, ErrUnknownTool
	}
	if parameters == nil {
		parameters = make(url.Values)
	}
	if region != "" {
		parameters.Set("RegionId", region)
	}
	parameters.Set("Action", action)
	parameters.Set("Version", version)
	parameters.Set("Format", "JSON")
	parameters.Set("AccessKeyId", string(cred.Bytes("access_key_id")))
	parameters.Set("SignatureMethod", "HMAC-SHA1")
	parameters.Set("SignatureVersion", "1.0")
	parameters.Set("SignatureNonce", signatureNonce())
	parameters.Set("Timestamp", time.Now().UTC().Format("2006-01-02T15:04:05Z"))
	parameters.Set("Signature", signRPC(parameters, cred.Bytes("access_key_secret")))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/", strings.NewReader(parameters.Encode()))
	if err != nil {
		return nil, ErrInput
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, raw, err := a.request(req, cred)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Code, Message string
		Success       *bool
	}
	if json.Unmarshal(raw, &envelope) != nil {
		if status < 200 || status >= 300 {
			return nil, &UpstreamError{Status: status, Stage: action}
		}
		return nil, errUncertainOutcome
	}
	if status < 200 || status >= 300 || envelope.Success != nil && !*envelope.Success {
		return nil, &UpstreamError{Status: status, VendorCode: envelope.Code, Reason: envelope.Message, Stage: action}
	}
	return raw, nil
}

// clientToken derives one idempotency token per API action. Reusing a single
// ClientToken across different actions or parameters makes Alibaba Cloud
// reject the request with IdempotentParameterMismatch. The token stays stable
// for retries of the same call and action, and never exceeds 64 bytes.
func clientToken(callID, step string) string {
	if callID == "" {
		return ""
	}
	token := callID
	if step != "" {
		token += "-" + step
	}
	if len(token) <= 64 {
		return token
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func signRPC(parameters url.Values, secret []byte) string {
	encode := func(s string) string { return strings.ReplaceAll(s, "+", "%20") }
	canonical := encode(parameters.Encode())
	key := append(append([]byte(nil), secret...), '&')
	defer clear(key)
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write([]byte("POST&%2F&" + encode(url.QueryEscape(canonical))))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (a aliyun) billing(ctx context.Context, cred *OpsCredential, includeBills bool) (json.RawMessage, error) {
	var balance struct {
		Data struct {
			AvailableAmount json.Number
			Currency        string
		}
	}
	if err := a.rpc(ctx, cred, "bss", "", "QueryAccountBalance", nil, &balance); err != nil {
		return nil, err
	}
	if !includeBills {
		return json.Marshal(map[string]string{"account": "Alibaba Cloud", "currency": balance.Data.Currency})
	}
	now := time.Now().UTC()
	view := OpsBilling{Status: "ok", Balance: moneyMinor(balance.Data.AvailableAmount, 1, balance.Data.Currency), FetchedAt: now.Format(time.RFC3339)}
	for _, month := range []struct {
		date time.Time
		out  **Money
	}{
		{now, &view.MonthToDate}, {time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC), &view.LastMonth},
	} {
		var bill struct {
			Data struct {
				PretaxAmount json.Number
				Currency     string
				Items        struct {
					Item []struct {
						ProductName  string
						PretaxAmount json.Number
					}
				}
			}
		}
		if err := a.rpc(ctx, cred, "bss", "", "QueryBillOverview", url.Values{"BillingCycle": {month.date.Format("2006-01")}}, &bill); err != nil {
			return nil, err
		}
		currency := bill.Data.Currency
		if currency == "" {
			currency = balance.Data.Currency
		}
		*month.out = moneyMinor(bill.Data.PretaxAmount, 1, currency)
		if month.out == &view.MonthToDate {
			for _, line := range bill.Data.Items.Item {
				if amount := moneyMinor(line.PretaxAmount, 1, currency); amount != nil {
					view.Items = append(view.Items, OpsBillItem{Label: line.ProductName, Amount: *amount})
				}
			}
			view.Items = topBillItems(view.Items)
		}
	}
	view.Forecast = billForecast(view.MonthToDate, now)
	return json.Marshal(view)
}

func (a aliyun) quote(ctx context.Context, cred *OpsCredential, in cloudArgs, start bool) (json.RawMessage, error) {
	if in.InstanceType == "" {
		return nil, ErrInput
	}
	if in.BandwidthMbps == 0 {
		in.BandwidthMbps = 5
	}
	if in.Image == "" {
		var response struct {
			Images struct{ Image []struct{ ImageId string } }
		}
		if err := a.rpc(ctx, cred, "ecs", in.Region, "DescribeImages", url.Values{
			"ImageFamily": {"acs:ubuntu_24_04_x64"}, "ImageOwnerAlias": {"system"}, "PageSize": {"10"},
		}, &response); err != nil {
			return nil, err
		}
		if len(response.Images.Image) == 0 {
			return nil, &UpstreamError{Status: http.StatusConflict, VendorCode: "server_sold_out"}
		}
		in.Image = response.Images.Image[0].ImageId
	}
	if !start && in.Zone == "" {
		var response struct {
			AvailableZones struct{ AvailableZone []struct{ ZoneId string } }
		}
		if err := a.rpc(ctx, cred, "ecs", in.Region, "DescribeAvailableResource", url.Values{
			"DestinationResource": {"InstanceType"}, "InstanceType": {in.InstanceType}, "InstanceChargeType": {"PostPaid"}, "IoOptimized": {"optimized"},
		}, &response); err != nil {
			return nil, err
		}
		if len(response.AvailableZones.AvailableZone) == 0 {
			return nil, &UpstreamError{Status: http.StatusConflict, VendorCode: "server_sold_out"}
		}
		in.Zone = response.AvailableZones.AvailableZone[0].ZoneId
	}
	params := url.Values{"InstanceType": {in.InstanceType}, "PriceUnit": {"Hour"}, "Amount": {"1"},
		"ImageId": {in.Image}, "InternetChargeType": {"PayByTraffic"}, "InternetMaxBandwidthOut": {strconv.Itoa(in.BandwidthMbps)}}
	if in.DiskGiB > 0 {
		params.Set("SystemDisk.Size", strconv.Itoa(in.DiskGiB))
	}
	if in.Zone != "" {
		params.Set("ZoneId", in.Zone)
	}
	var quote struct {
		PriceInfo struct {
			Price struct {
				TradePrice json.Number
				Currency   string
			}
		}
	}
	if err := a.rpc(ctx, cred, "ecs", in.Region, "DescribePrice", params, &quote); err != nil {
		return nil, err
	}
	price := quote.PriceInfo.Price
	unit, estimate := moneyMinor(price.TradePrice, 1, price.Currency), moneyMinor(price.TradePrice, 730, price.Currency)
	if start {
		return cloudPreview(text("zh", "ops.preview.start_server", nil), text("en", "ops.preview.start_server", nil), in, unit, nil, estimate, in.InstanceID, in.InstanceType, price.TradePrice, price.Currency)
	}
	stable := []any{in.InstanceType, in.Region, in.Image, in.DiskGiB, in.BandwidthMbps, price.TradePrice, price.Currency}
	// Added only when given, so that a quote without SSH sources hashes as before.
	if len(in.SSHCIDRs) > 0 {
		cidrs, err := aliCIDRs(in.SSHCIDRs, false)
		if err != nil {
			return nil, err
		}
		in.SSHCIDRs, stable = cidrs, append(stable, cidrs)
	}
	return cloudPreview(text("zh", "ops.preview.create_server", nil), text("en", "ops.preview.create_server", nil), in, unit, nil, estimate, stable...)
}

var ErrInstanceMissing = errors.New("server instance not found")

func (a aliyun) instance(ctx context.Context, cred *OpsCredential, in cloudArgs) (aliInstance, error) {
	if in.InstanceID == "" {
		return aliInstance{}, ErrInput
	}
	var response aliInstances
	ids, _ := json.Marshal([]string{in.InstanceID})
	if err := a.rpc(ctx, cred, "ecs", in.Region, "DescribeInstances", url.Values{"InstanceIds": {string(ids)}}, &response); err != nil {
		return aliInstance{}, err
	}
	if len(response.Instances.Instance) == 0 {
		return aliInstance{}, ErrInstanceMissing
	}
	return response.Instances.Instance[0], nil
}

func (a aliyun) resources(ctx context.Context, cred *OpsCredential, input cloudArgs, named bool) (json.RawMessage, error) {
	page, err := nextPage(input.Cursor)
	if err != nil {
		return nil, err
	}
	view := OpsResources{Status: "ok", Rows: []OpsResource{}, FetchedAt: time.Now().UTC().Format(time.RFC3339)}
	params := url.Values{"PageNumber": {strconv.Itoa(page)}, "PageSize": {"50"}}
	if input.CallID != "" {
		if input.Kind != "" && input.Kind != "server" {
			return nil, ErrInput
		}
		params.Set("Tag.1.Key", "kite-call")
		params.Set("Tag.1.Value", input.CallID)
	}
	if input.Kind == "region" {
		return a.regionList(ctx, cred, input.Region, view)
	}
	if input.Kind == "" || input.Kind == "server" {
		var response aliInstances
		if err := a.rpc(ctx, cred, "ecs", input.Region, "DescribeInstances", params, &response); err != nil {
			return nil, err
		}
		view.Total = response.TotalCount
		for _, instance := range response.Instances.Instance {
			var callID string
			for _, tag := range instance.Tags.Tag {
				if tag.TagKey == "kite-call" {
					callID = tag.TagValue
				}
			}
			view.Rows = append(view.Rows, OpsResource{ID: instance.InstanceID, Kind: "server", Name: instance.InstanceName,
				Region: input.Region, State: strings.ToLower(instance.Status), Detail: instance.InstanceType, KiteManaged: callID != "",
				CallID: callID, ReleaseAt: releaseTime(instance.AutoReleaseTime),
				PublicAddresses: opsPublicAddresses(instance.PublicIpAddress.IpAddress, instance.EipAddress.IpAddress),
				Actions:         []string{"start", "stop", "release"}})
		}
	} else {
		var action, collection, item, idField, name, product string
		switch input.Kind {
		case "disk":
			action, collection, item, idField, name, product = "DescribeDisks", "Disks", "Disk", "DiskId", "DiskName", "ecs"
		case "snapshot":
			action, collection, item, idField, name, product = "DescribeSnapshots", "Snapshots", "Snapshot", "SnapshotId", "SnapshotName", "ecs"
		case "ip":
			action, collection, item, idField, name, product = "DescribeEipAddresses", "EipAddresses", "EipAddress", "AllocationId", "IpAddress", "vpc"
		case "security_group":
			action, collection, item, idField, name, product = "DescribeSecurityGroups", "SecurityGroups", "SecurityGroup", "SecurityGroupId", "SecurityGroupName", "ecs"
		case "vpc":
			action, collection, item, idField, name, product = "DescribeVpcs", "Vpcs", "Vpc", "VpcId", "VpcName", "vpc"
		default:
			return nil, ErrInput
		}
		var response map[string]json.RawMessage
		if err := a.rpc(ctx, cred, product, input.Region, action, params, &response); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(response["TotalCount"], &view.Total)
		var arrays map[string][]map[string]json.RawMessage
		_ = json.Unmarshal(response[collection], &arrays)
		for _, row := range arrays[item] {
			read := func(key string) string { var v string; _ = json.Unmarshal(row[key], &v); return v }
			view.Rows = append(view.Rows, OpsResource{ID: read(idField), Kind: input.Kind, Name: read(name), State: read("Status"),
				Region: input.Region, Actions: []string{}})
		}
	}
	if page*50 < view.Total {
		view.Next = strconv.Itoa(page + 1)
	}
	if named {
		count := view.Total
		view.Kinds = []OpsKindCount{{Kind: cmp.Or(input.Kind, "server"), Status: "ok", Count: &count}}
		view.Regions = []OpsRegion{opsRegion(input.Region, "")}
	}
	return json.Marshal(view)
}

type aliDisk struct {
	DiskId, DiskName, Type, Category, DiskChargeType string
	PerformanceLevel                                 string
	Size                                             int
	DeleteWithInstance, DeleteAutoSnapshot           bool
}

func (a aliyun) disks(ctx context.Context, cred *OpsCredential, in cloudArgs) ([]aliDisk, error) {
	var response struct{ Disks struct{ Disk []aliDisk } }
	err := a.rpc(ctx, cred, "ecs", in.Region, "DescribeDisks", url.Values{"InstanceId": {in.InstanceID}, "PageSize": {"100"}}, &response)
	return response.Disks.Disk, err
}

func (a aliyun) releasePreview(ctx context.Context, cred *OpsCredential, in aliArgs) (json.RawMessage, error) {
	instance, err := a.instance(ctx, cred, in.cloudArgs)
	if err != nil {
		return nil, err
	}
	disks, err := a.disks(ctx, cred, in.cloudArgs)
	if err != nil {
		return nil, err
	}
	view := struct {
		cloudQuote
		ReleaseEIPID string `json:"releaseEipId,omitempty"`
		Region       string `json:"region"`
	}{Region: in.Region, cloudQuote: cloudQuote{OpsPreview: OpsPreview{Summary: LocalText{ZH: text("zh", "ops.preview.release_server", nil), EN: text("en", "ops.preview.release_server", nil)}, Lines: []LocalText{}}}}
	view.Deletes = append(view.Deletes, OpsPreviewItem{Kind: "server", Name: instance.InstanceName, ID: instance.InstanceID})
	deletes := []string{instance.InstanceID}
	var billed, free []string
	for _, disk := range disks {
		item := OpsPreviewItem{Kind: "disk", Name: disk.DiskName, ID: disk.DiskId}
		if item.Name == "" {
			item.Name = disk.DiskId
		}
		remove := disk.DeleteWithInstance
		if disk.Type == "system" && in.DeleteDisks != nil {
			remove = *in.DeleteDisks
		}
		if remove {
			deletes, view.Deletes = append(deletes, disk.DiskId), append(view.Deletes, item)
		} else {
			billed, view.KeepsBilled = append(billed, disk.DiskId), append(view.KeepsBilled, item)
		}
		var snapshots struct {
			Snapshots struct {
				Snapshot []struct{ SnapshotId, SnapshotName, SnapshotType string }
			}
		}
		if err := a.rpc(ctx, cred, "ecs", in.Region, "DescribeSnapshots", url.Values{"DiskId": {disk.DiskId}, "PageSize": {"100"}}, &snapshots); err != nil {
			return nil, err
		}
		for _, snapshot := range snapshots.Snapshots.Snapshot {
			// DescribeSnapshots reports automatic snapshots as "auto" or "timer".
			auto := strings.EqualFold(snapshot.SnapshotType, "auto") || strings.EqualFold(snapshot.SnapshotType, "timer")
			item := OpsPreviewItem{Kind: "snapshot", Name: snapshot.SnapshotName, ID: snapshot.SnapshotId, ParentID: disk.DiskId, Auto: auto}
			if remove && disk.DeleteAutoSnapshot && auto {
				deletes, view.Deletes = append(deletes, snapshot.SnapshotId), append(view.Deletes, item)
			} else {
				billed, view.KeepsBilled = append(billed, snapshot.SnapshotId), append(view.KeepsBilled, item)
			}
		}
	}
	for _, ip := range instance.PublicIpAddress.IpAddress {
		deletes = append(deletes, ip)
		view.Deletes = append(view.Deletes, OpsPreviewItem{Kind: "ip", Name: ip, ID: ip, ParentID: instance.InstanceID})
	}
	if instance.EipAddress.AllocationId != "" {
		item := OpsPreviewItem{Kind: "ip", Name: instance.EipAddress.IpAddress, ID: instance.EipAddress.AllocationId}
		if in.ReleaseEIP != nil && *in.ReleaseEIP {
			view.ReleaseEIPID = instance.EipAddress.AllocationId
			deletes, view.Deletes = append(deletes, view.ReleaseEIPID), append(view.Deletes, item)
		} else {
			billed, view.KeepsBilled = append(billed, instance.EipAddress.AllocationId), append(view.KeepsBilled, item)
			view.Lines = append(view.Lines, opsLocalized("ops.release.eip_kept", nil))
		}
	}
	for _, id := range instance.SecurityGroupIds.SecurityGroupId {
		group, exclusive, err := a.releaseGroup(ctx, cred, in.Region, id, instance.InstanceID)
		if err != nil {
			return nil, err
		}
		name := group.SecurityGroupName
		if name == "" {
			name = id
		}
		item := OpsPreviewItem{Kind: "security_group", Name: name, ID: id}
		if exclusive {
			deletes, view.Deletes = append(deletes, id), append(view.Deletes, item)
			view.DeleteGroups = append(view.DeleteGroups, id)
		} else {
			free, view.KeepsFree = append(free, id), append(view.KeepsFree, item)
		}
	}
	slices.Sort(deletes)
	slices.Sort(billed)
	slices.Sort(free)
	view.HashFields = []any{deletes, billed, free, in.DeleteDisks}
	if in.ReleaseEIP != nil {
		view.HashFields = append(view.HashFields, in.ReleaseEIP)
	}
	return json.Marshal(view)
}

type cloudNetwork struct {
	VpcID, SubnetID, SecurityGroupID, Zone  string
	CreatedVpc, CreatedSubnet, CreatedGroup bool
}

func (a aliyun) networkList(ctx context.Context, cred *OpsCredential, region string) (json.RawMessage, error) {
	result := make(map[string]json.RawMessage)
	for _, request := range []struct{ kind, product, action string }{
		{"vpcs", "vpc", "DescribeVpcs"}, {"subnets", "vpc", "DescribeVSwitches"}, {"securityGroups", "ecs", "DescribeSecurityGroups"},
	} {
		value, err := a.rpcRaw(ctx, cred, request.product, region, request.action, url.Values{"PageSize": {"50"}})
		if err != nil {
			return nil, err
		}
		result[request.kind] = value
	}
	return json.Marshal(result)
}

func (a aliyun) networkByCall(ctx context.Context, cred *OpsCredential, region, callID string) (cloudNetwork, error) {
	var groups struct {
		SecurityGroups struct {
			SecurityGroup []struct{ SecurityGroupId, VpcId string }
		}
	}
	if err := a.rpc(ctx, cred, "ecs", region, "DescribeSecurityGroups", url.Values{"Tag.1.Key": {"kite-call"}, "Tag.1.Value": {callID}}, &groups); err != nil {
		return cloudNetwork{}, err
	}
	if len(groups.SecurityGroups.SecurityGroup) != 1 {
		return cloudNetwork{}, nil
	}
	group := groups.SecurityGroups.SecurityGroup[0]
	var switches struct {
		VSwitches struct {
			VSwitch []struct{ VSwitchId, ZoneId string }
		}
	}
	err := a.rpc(ctx, cred, "vpc", region, "DescribeVSwitches", url.Values{"VpcId": {group.VpcId}, "IsDefault": {"true"}}, &switches)
	if err != nil || len(switches.VSwitches.VSwitch) == 0 {
		return cloudNetwork{}, err
	}
	subnet := switches.VSwitches.VSwitch[0]
	return cloudNetwork{VpcID: group.VpcId, SecurityGroupID: group.SecurityGroupId, SubnetID: subnet.VSwitchId, Zone: subnet.ZoneId}, nil
}

func normalizeEnsureNetwork(in aliArgs) (region, zone, instanceType string, cidrs []string, err error) {
	if !validRegion(in.Region) || in.InstanceType == "" || len(in.SSHCIDRs) == 0 {
		return "", "", "", nil, ErrInput
	}
	cidrs, err = aliCIDRs(in.SSHCIDRs, false)
	if err != nil {
		return "", "", "", nil, err
	}
	return in.Region, in.Zone, in.InstanceType, cidrs, nil
}

func ensureNetworkFields(in aliArgs) ([]any, error) {
	region, zone, instanceType, cidrs, err := normalizeEnsureNetwork(in)
	if err != nil {
		return nil, err
	}
	return []any{region, zone, instanceType, cidrs}, nil
}

func ensureNetworkPreview(in aliArgs) (json.RawMessage, error) {
	region, zone, instanceType, cidrs, err := normalizeEnsureNetwork(in)
	if err != nil {
		return nil, err
	}
	parts := []string{region}
	if zone != "" {
		parts = append(parts, zone)
	}
	parts = append(parts, instanceType)
	config := strings.Join(parts, " · ")
	view := struct {
		OpsPreview
		HashFields []any `json:"hashFields"`
	}{
		OpsPreview: OpsPreview{
			Summary: opsLocalized("ops.preview.ensure_network", nil),
			Lines: []LocalText{
				{ZH: config, EN: config},
				opsLocalized("ops.preview.ssh_sources", map[string]any{"sources": strings.Join(cidrs, ", ")}),
				opsLocalized("ops.preview.ensure_network_hint", nil),
			},
		},
		HashFields: []any{region, zone, instanceType, cidrs},
	}
	return json.Marshal(view)
}

func (a aliyun) stopPreview(ctx context.Context, cred *OpsCredential, in aliArgs) (json.RawMessage, error) {
	instance, err := a.instance(ctx, cred, in.cloudArgs)
	if err != nil {
		return nil, err
	}
	name := instance.InstanceName
	if name == "" {
		name = in.InstanceID
	}
	config := strings.Trim(strings.Join([]string{name, instance.InstanceType, in.Region}, " · "), " ·")
	return json.Marshal(OpsPreview{
		Summary: opsLocalized("ops.preview.stop_server", nil),
		Lines: []LocalText{
			{ZH: config, EN: config},
			opsLocalized("ops.preview.stop_billing", nil),
		},
	})
}

func (a aliyun) ensureNetwork(ctx context.Context, cred *OpsCredential, in cloudArgs, callID string) (network cloudNetwork, failure error) {
	if callID == "" || len(in.SSHCIDRs) == 0 {
		return network, ErrInput
	}
	cidrs, err := aliCIDRs(in.SSHCIDRs, false)
	if err != nil {
		return network, err
	}
	defer func() {
		if failure != nil {
			failure = withCleanupFailure(failure, a.cleanupNetwork(ctx, cred, in.Region, network))
		}
	}()
	var switches struct {
		VSwitches struct {
			VSwitch []struct{ VSwitchId, VpcId, ZoneId, Status string }
		}
	}
	params := url.Values{"IsDefault": {"true"}, "PageSize": {"50"}}
	if in.Zone != "" {
		params.Set("ZoneId", in.Zone)
	}
	if err := a.rpc(ctx, cred, "vpc", in.Region, "DescribeVSwitches", params, &switches); err != nil {
		return network, err
	}
	if len(switches.VSwitches.VSwitch) > 0 {
		subnet := switches.VSwitches.VSwitch[0]
		network.SubnetID, network.VpcID, network.Zone = subnet.VSwitchId, subnet.VpcId, subnet.ZoneId
		if subnet.Status != "" && !strings.EqualFold(subnet.Status, "Available") {
			if err := a.waitVSwitch(ctx, cred, in.Region, subnet.VSwitchId); err != nil {
				return network, atStage("DescribeVSwitches", err)
			}
		}
	} else {
		if in.Zone == "" {
			return network, ErrInput
		}
		var vpc struct{ VpcId string }
		if err := a.rpc(ctx, cred, "vpc", in.Region, "CreateVpc", url.Values{"VpcName": {"kite-servers"}, "CidrBlock": {"192.168.0.0/16"}, "ClientToken": {clientToken(callID, "vpc")}, "Tag.1.Key": {"kite-managed"}, "Tag.1.Value": {"1"}, "Tag.2.Key": {"kite-call"}, "Tag.2.Value": {callID}}, &vpc); err != nil {
			return network, err
		}
		network.VpcID, network.CreatedVpc = vpc.VpcId, true
		if network.VpcID == "" {
			return network, atStage("CreateVpc", errBadReply)
		}
		if err := a.waitVPC(ctx, cred, in.Region, network.VpcID); err != nil {
			return network, atStage("CreateVpc", err)
		}
		var subnet struct{ VSwitchId string }
		if err := a.rpc(ctx, cred, "vpc", in.Region, "CreateVSwitch", url.Values{"VpcId": {network.VpcID}, "ZoneId": {in.Zone}, "CidrBlock": {"192.168.0.0/24"}, "VSwitchName": {"kite-servers"}, "ClientToken": {clientToken(callID, "vswitch")}, "Tag.1.Key": {"kite-managed"}, "Tag.1.Value": {"1"}, "Tag.2.Key": {"kite-call"}, "Tag.2.Value": {callID}}, &subnet); err != nil {
			return network, err
		}
		network.SubnetID, network.Zone, network.CreatedSubnet = subnet.VSwitchId, in.Zone, true
		if network.SubnetID == "" {
			return network, atStage("CreateVSwitch", errBadReply)
		}
		if err := a.waitVSwitch(ctx, cred, in.Region, network.SubnetID); err != nil {
			return network, atStage("CreateVSwitch", err)
		}
	}
	reused, err := a.reusableGroup(ctx, cred, in.Region, network.VpcID, cidrs)
	if err != nil {
		return network, err
	}
	if reused != "" {
		network.SecurityGroupID = reused
		return network, nil
	}
	var group struct{ SecurityGroupId string }
	if err := a.rpc(ctx, cred, "ecs", in.Region, "CreateSecurityGroup", url.Values{"VpcId": {network.VpcID}, "SecurityGroupName": {"kite-servers"}, "ClientToken": {clientToken(callID, "security-group")}, "Tag.1.Key": {"kite-managed"}, "Tag.1.Value": {"1"}, "Tag.2.Key": {"kite-call"}, "Tag.2.Value": {callID}}, &group); err != nil {
		return network, err
	}
	network.SecurityGroupID, network.CreatedGroup = group.SecurityGroupId, true
	if network.SecurityGroupID == "" {
		return network, atStage("CreateSecurityGroup", errBadReply)
	}
	permissions := url.Values{"SecurityGroupId": {group.SecurityGroupId}}
	for i, cidr := range cidrs {
		key := "Permissions." + strconv.Itoa(i+1) + "."
		permissions.Set(key+"IpProtocol", "tcp")
		permissions.Set(key+"PortRange", "22/22")
		field := "SourceCidrIp"
		if strings.Contains(cidr, ":") {
			field = "Ipv6SourceCidrIp"
		}
		permissions.Set(key+field, cidr)
	}
	return network, a.rpc(ctx, cred, "ecs", in.Region, "AuthorizeSecurityGroup", permissions, nil)
}

var (
	vpcNotFoundCodes           = []string{"InvalidVpcId.NotFound"}
	vswitchNotFoundCodes       = []string{"InvalidVSwitchId.NotFound", "IncorrectVSwitchId"}
	securityGroupNotFoundCodes = []string{"InvalidSecurityGroup.NotFound", "InvalidSecurityGroupId.NotFound"}
)

func (a aliyun) cleanupNetwork(ctx context.Context, cred *OpsCredential, region string, network cloudNetwork) []string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	var remaining []string
	if network.CreatedGroup && network.SecurityGroupID != "" {
		if left := a.cleanupSecurityGroup(ctx, cred, region, network.SecurityGroupID); left != "" {
			remaining = append(remaining, left)
		}
	}
	if network.CreatedSubnet && network.SubnetID != "" {
		if left := a.cleanupVSwitch(ctx, cred, region, network.SubnetID); left != "" {
			remaining = append(remaining, left)
		}
	}
	if network.CreatedVpc && network.VpcID != "" {
		if left := a.cleanupVPC(ctx, cred, region, network.VpcID); left != "" {
			remaining = append(remaining, left)
		}
	}
	return remaining
}

func sleepCtx(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func resourceGone(err error, codes []string) bool {
	var upstream *UpstreamError
	return errors.As(err, &upstream) && slices.Contains(codes, upstream.VendorCode)
}

func cleanupLeftover(kind, id string, err error) string {
	reason := "cleanup timed out"
	var upstream *UpstreamError
	if errors.As(err, &upstream) {
		reason = "HTTP " + strconv.Itoa(upstream.Status)
		if upstream.VendorCode != "" {
			reason = upstream.VendorCode
		}
		if upstream.Stage != "" {
			reason += " at " + upstream.Stage
		}
	} else if err != nil {
		reason = cleanMessage(err.Error())
	}
	return kind + " " + id + ": " + reason
}

func cleanupRetryable(err error) bool {
	var upstream *UpstreamError
	if !errors.As(err, &upstream) {
		return false
	}
	if upstream.Status >= 500 || upstream.Status == 408 || upstream.Status == 409 || upstream.Status == 429 {
		return true
	}
	for _, marker := range []string{
		"IncorrectVpcStatus", "IncorrectVSwitchStatus", "IncorrectStatus", "DependencyViolation",
		"TaskConflict", "ServiceBusy", "SystemBusy", "ConcurrentOperation", "Processing", "TOKEN_PROCESSING", "Throttling",
	} {
		if strings.Contains(upstream.VendorCode, marker) {
			return true
		}
	}
	return false
}

func (a aliyun) cleanupSecurityGroup(ctx context.Context, cred *OpsCredential, region, id string) string {
	var lastErr error
	for ctx.Err() == nil {
		err := a.rpc(ctx, cred, "ecs", region, "DeleteSecurityGroup", url.Values{"SecurityGroupId": {id}}, nil)
		if err == nil || resourceGone(err, securityGroupNotFoundCodes) {
			return ""
		}
		lastErr = err
		if !cleanupRetryable(err) {
			return cleanupLeftover("security_group", id, err)
		}
		if !sleepCtx(ctx, 500*time.Millisecond) {
			break
		}
	}
	if lastErr != nil {
		return cleanupLeftover("security_group", id, lastErr)
	}
	return cleanupLeftover("security_group", id, ctx.Err())
}

func (a aliyun) cleanupVSwitch(ctx context.Context, cred *OpsCredential, region, id string) string {
	return cleanupDeleteAndConfirm(ctx, "vswitch", id, vswitchNotFoundCodes,
		func(attempt context.Context) error {
			return a.rpc(attempt, cred, "vpc", region, "DeleteVSwitch", url.Values{"VSwitchId": {id}}, nil)
		},
		func(attempt context.Context) (bool, error) {
			return a.vswitchPresent(attempt, cred, region, id)
		})
}

func (a aliyun) cleanupVPC(ctx context.Context, cred *OpsCredential, region, id string) string {
	return cleanupDeleteAndConfirm(ctx, "vpc", id, vpcNotFoundCodes,
		func(attempt context.Context) error {
			return a.rpc(attempt, cred, "vpc", region, "DeleteVpc", url.Values{"VpcId": {id}}, nil)
		},
		func(attempt context.Context) (bool, error) {
			return a.vpcPresent(attempt, cred, region, id)
		})
}

func cleanupDeleteAndConfirm(ctx context.Context, kind, id string, notFoundCodes []string,
	remove func(context.Context) error, present func(context.Context) (bool, error)) string {
	var lastErr error
	for ctx.Err() == nil {
		err := remove(ctx)
		if err == nil {
			return waitCleanupGone(ctx, kind, id, present)
		}
		if resourceGone(err, notFoundCodes) {
			stillThere, checkErr := present(ctx)
			if checkErr == nil && !stillThere {
				return ""
			}
			if checkErr == nil {
				lastErr = err
				if !sleepCtx(ctx, 500*time.Millisecond) {
					break
				}
				continue
			}
			lastErr = checkErr
			if !cleanupRetryable(checkErr) {
				return cleanupLeftover(kind, id, checkErr)
			}
			if !sleepCtx(ctx, 500*time.Millisecond) {
				break
			}
			continue
		}
		lastErr = err
		if !cleanupRetryable(err) {
			return cleanupLeftover(kind, id, err)
		}
		if !sleepCtx(ctx, 500*time.Millisecond) {
			break
		}
	}
	if lastErr != nil {
		return cleanupLeftover(kind, id, lastErr)
	}
	return cleanupLeftover(kind, id, ctx.Err())
}

func waitCleanupGone(ctx context.Context, kind, id string, present func(context.Context) (bool, error)) string {
	var lastErr error
	for ctx.Err() == nil {
		stillThere, err := present(ctx)
		if err == nil && !stillThere {
			return ""
		}
		lastErr = err
		if err != nil && !cleanupRetryable(err) {
			return cleanupLeftover(kind, id, err)
		}
		if !sleepCtx(ctx, 500*time.Millisecond) {
			break
		}
	}
	if lastErr != nil {
		return cleanupLeftover(kind, id, lastErr)
	}
	return cleanupLeftover(kind, id, ctx.Err())
}

func (a aliyun) vswitchPresent(ctx context.Context, cred *OpsCredential, region, id string) (bool, error) {
	var result struct {
		VSwitches struct{ VSwitch []struct{ VSwitchId string } }
	}
	if err := a.rpc(ctx, cred, "vpc", region, "DescribeVSwitches", url.Values{"VSwitchId": {id}}, &result); err != nil {
		if resourceGone(err, vswitchNotFoundCodes) {
			return false, nil
		}
		return false, err
	}
	for _, subnet := range result.VSwitches.VSwitch {
		if subnet.VSwitchId == id {
			return true, nil
		}
	}
	return false, nil
}

func (a aliyun) vpcPresent(ctx context.Context, cred *OpsCredential, region, id string) (bool, error) {
	var result struct {
		Vpcs struct{ Vpc []struct{ VpcId string } }
	}
	if err := a.rpc(ctx, cred, "vpc", region, "DescribeVpcs", url.Values{"VpcId": {id}}, &result); err != nil {
		if resourceGone(err, vpcNotFoundCodes) {
			return false, nil
		}
		return false, err
	}
	for _, vpc := range result.Vpcs.Vpc {
		if vpc.VpcId == id {
			return true, nil
		}
	}
	return false, nil
}

func (a aliyun) create(ctx context.Context, cred *OpsCredential, in aliArgs, callID string) (json.RawMessage, error) {
	quote := aliyunQuoteFrom(ctx)
	if in.enhanced() && quote == nil {
		return nil, ErrAliyunPreviewStale
	}
	spec := in.spec()
	if quote != nil {
		spec = quote.Spec
	}
	// SSH sources the user approved win over the arguments of this call. A quote
	// without them leaves the arguments, which the host may fill in at create time.
	// The website profile compares them too, so a changed list is reported instead
	// of silently ignored.
	frozen := aliyunSSHCIDRsFrom(ctx)
	if quote != nil {
		frozen = quote.Spec.SSHCIDRs
	}
	if in.SSHCIDRs != nil {
		cidrs, err := aliCIDRs(in.SSHCIDRs, false)
		if err != nil {
			return nil, err
		}
		if (spec.Ingress == aliWebsite || len(frozen) > 0) && !slices.Equal(cidrs, frozen) {
			return nil, ErrAliyunPreviewStale
		}
	}
	if spec.Ingress != aliWebsite && len(frozen) > 0 {
		in.SSHCIDRs = frozen
	}
	a.state.autoRelease = in.AutoReleaseAt != nil
	if spec.InstanceType == "" || spec.Image == "" || spec.DiskGiB <= 0 {
		return nil, ErrInput
	}
	var network cloudNetwork
	var err error
	if a.state.autoRelease {
		if err := a.systemDiskOnly(ctx, cred, spec.Region, spec.Image); err != nil {
			return nil, err
		}
	}
	if spec.Ingress == aliWebsite {
		network, err = a.ensureWebsiteNetwork(ctx, cred, spec, callID)
	} else {
		in.cloudArgs.Zone, in.cloudArgs.Region = spec.Zone, spec.Region
		network, err = a.ensureNetwork(ctx, cred, in.cloudArgs, callID)
	}
	if err != nil {
		return nil, err
	}
	var response struct {
		InstanceIdSets struct{ InstanceIdSet []string }
	}
	params := url.Values{
		"InstanceType": {spec.InstanceType}, "ImageId": {spec.Image}, "InstanceName": {spec.Name}, "ZoneId": {network.Zone},
		"SystemDisk.Size": {strconv.Itoa(spec.DiskGiB)}, "InstanceChargeType": {"PostPaid"}, "Amount": {"1"}, "MinAmount": {"1"},
		"InternetChargeType": {"PayByTraffic"}, "InternetMaxBandwidthOut": {"5"}, "VSwitchId": {network.SubnetID}, "SecurityGroupId": {network.SecurityGroupID},
		"ClientToken": {clientToken(callID, "")}, "Tag.1.Key": {"kite-call"}, "Tag.1.Value": {callID}, "UserData": {base64.StdEncoding.EncodeToString([]byte(in.UserData))},
	}
	if quote != nil {
		params.Set("InternetMaxBandwidthOut", strconv.Itoa(aliECSBandwidth(spec)))
		setAliSpot(params, spec.Spot, true)
		if spec.SystemDiskCategory != "" {
			params.Set("SystemDisk.Category", spec.SystemDiskCategory)
		}
		if spec.MetadataTokens != "" {
			params.Set("HttpTokens", spec.MetadataTokens)
		}
		aliTags(params, spec.Tags, 2)
		if in.AutoReleaseAt != nil {
			params.Set("AutoReleaseTime", in.releaseAt())
		}
		dryRun := make(url.Values, len(params)+1)
		for key, values := range params {
			dryRun[key] = values
		}
		dryRun.Set("DryRun", "true")
		dryRun.Set("ClientToken", clientToken(callID, "dry"))
		if err := a.rpc(ctx, cred, "ecs", spec.Region, "RunInstances", dryRun, nil); err != nil {
			var upstream *UpstreamError
			if !errors.As(err, &upstream) || upstream.VendorCode != "DryRunOperation" {
				return nil, withCleanupFailure(err, a.cleanupNetwork(ctx, cred, spec.Region, network))
			}
		}
	}
	a.state.mayExist = true // from here on a failure may leave a server behind
	err = a.rpc(ctx, cred, "ecs", spec.Region, "RunInstances", params, &response)
	if err != nil {
		rejected := definitelyRejected(err)
		a.state.mayExist = !rejected
		if rejected {
			err = withCleanupFailure(err, a.cleanupNetwork(ctx, cred, spec.Region, network))
		}
		return nil, err
	}
	if len(response.InstanceIdSets.InstanceIdSet) != 1 {
		return nil, errUncertainOutcome
	}
	id := response.InstanceIdSets.InstanceIdSet[0]
	if quote == nil {
		return json.Marshal(cloudCreated{InstanceID: id, Region: spec.Region})
	}
	result := map[string]any{"instanceId": id, "region": spec.Region, "prices": quote.Prices}
	a.state.instanceID, a.state.region = id, spec.Region
	a.state.add("server", id)
	if network.CreatedGroup {
		a.state.add("security_group", network.SecurityGroupID)
	}
	if spec.PublicIP == "eip" {
		address, err := a.allocateEIP(ctx, cred, spec, callID)
		if err != nil {
			return nil, aliPartialCreate(err)
		}
		a.state.add("ip", address.AllocationId)
		if err := aliWait(ctx, func(attempt context.Context) (bool, error) {
			instance, err := a.instance(attempt, cred, cloudArgs{Region: spec.Region, InstanceID: id})
			if errors.Is(err, ErrInstanceMissing) {
				return false, nil
			}
			return instance.Status == "Running", err
		}); err != nil {
			return nil, aliPartialCreate(err)
		}
		if address.InstanceId != id || address.Status != "InUse" {
			if address.InstanceId != "" {
				return nil, aliPartialCreate(ErrAliyunPreviewStale)
			}
			address, err = a.bindEIP(ctx, cred, spec.Region, address.AllocationId, id, callID)
			if err != nil {
				return nil, aliPartialCreate(err)
			}
		}
		result["eipId"], result["publicIpAddress"] = address.AllocationId, address.IpAddress
	}
	if a.state.autoRelease {
		read, complete, err := a.readCreated(ctx, cred, spec.Region, id, wantsIP(spec), true)
		a.state.addRead(spec, read)
		if !complete {
			if err == nil {
				err = errUncertainOutcome
			}
			return nil, aliPartialCreate(err)
		}
		read.addTo(result, spec)
		result["created"] = a.state.created
	}
	return json.Marshal(result)
}

// partialCreateError keeps the failure out of the outcome-unknown path while
// preserving the original upstream error for diagnostics.
type partialCreateError struct {
	Err error
}

func (e *partialCreateError) Error() string { return e.Err.Error() }
func (e *partialCreateError) Unwrap() error { return e.Err }

func aliPartialCreate(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &partialCreateError{Err: err}
}

func appendAliReceipt(raw json.RawMessage, field string, value any) (json.RawMessage, error) {
	var receipt map[string]json.RawMessage
	if json.Unmarshal(raw, &receipt) != nil || receipt == nil {
		return nil, errUncertainOutcome
	}
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	receipt[field] = body
	return json.Marshal(receipt)
}
