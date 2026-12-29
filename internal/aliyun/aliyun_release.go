package aliyun

// Servers with a release time: what a call created, how much it can cost, and
// what a failure may have left behind.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lumenlanai/kite/pluginsdk/server"
)

type createdResource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// createState records how far a create_server call got.
type createState struct {
	autoRelease, mayExist bool
	instanceID, region    string
	created               []createdResource
}

// failed marks a failure with notCreated only when no server can exist: the
// real create request was never sent, or Alibaba Cloud refused it.
func (s *createState) failed(err error) server.Result {
	code, body, detail := failureCode(err), map[string]any{}, ""
	if errors.Is(err, errImage) {
		body["field"], detail = "image", " (image)"
	}
	if !s.mayExist {
		body["notCreated"] = true
	} else {
		if s.autoRelease || processingError(err) {
			code = "ops_outcome_unknown"
		}
		if s.instanceID != "" {
			body["instanceId"], body["region"], body["created"] = s.instanceID, s.region, s.created
		}
	}
	body["code"] = string(code)
	stage, upstreamCode, upstreamMessage, upstreamStatus := errorDetails(err)
	if stage != "" {
		body["stage"] = stage
	}
	if upstreamCode != "" {
		body["upstreamCode"] = upstreamCode
	}
	if upstreamMessage != "" {
		body["upstreamMessage"] = upstreamMessage
	}
	if upstreamStatus != 0 {
		body["upstreamStatus"] = upstreamStatus
	}
	message := "Tool execution failed: " + string(code) + detail
	if stage != "" || upstreamCode != "" {
		message += " ("
		if stage != "" {
			message += stage
		}
		if stage != "" && upstreamCode != "" {
			message += ": "
		}
		if upstreamCode != "" {
			message += upstreamCode
		}
		message += ")"
	}
	if upstreamMessage != "" {
		message += ": " + upstreamMessage
	}
	var cleanup *cleanupIncompleteError
	if errors.As(err, &cleanup) && len(cleanup.Remaining) > 0 {
		body["cleanupRemaining"] = cleanup.Remaining
		message += "; cleanup remaining: " + strings.Join(cleanup.Remaining, "; ")
	}
	text, _ := json.Marshal(map[string]string{"type": "text", "text": message})
	return server.Result{Content: []json.RawMessage{text}, StructuredContent: body, IsError: true}
}

func errorDetails(err error) (stage, code, message string, status int) {
	var upstream *UpstreamError
	if errors.As(err, &upstream) {
		code, message, status, stage = upstream.VendorCode, cleanMessage(upstream.Reason), upstream.Status, upstream.Stage
	}
	var staged *stageError
	if errors.As(err, &staged) && stage == "" {
		stage = staged.Stage
	}
	return
}

func cleanMessage(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if runes := []rune(value); len(runes) > 240 {
		value = string(runes[:240]) + "…"
	}
	return value
}

func isProcessingCode(code string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(code, "_", ""))
	return strings.Contains(normalized, "idempot") || strings.Contains(normalized, "tokenprocessing")
}

func processingError(err error) bool {
	var vendor *UpstreamError
	return errors.As(err, &vendor) && isProcessingCode(vendor.VendorCode)
}

// definitelyRejected reports a refusal that cannot have created anything. A
// repeated client token is excluded: an earlier request may still succeed.
func definitelyRejected(err error) bool {
	var vendor *UpstreamError
	return errors.As(err, &vendor) && vendor.Status >= 400 && vendor.Status < 500 && vendor.Status != 408 &&
		vendor.VendorCode != "" && !isProcessingCode(vendor.VendorCode)
}

func wantsIP(spec OpsServerSpec) bool {
	return spec.PublicIP == "eip" || aliECSBandwidth(spec) > 0
}

// releaseTime normalizes AutoReleaseTime, which DescribeInstances may return
// without seconds.
func releaseTime(value string) string {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00"} {
		if at, err := time.Parse(layout, value); err == nil {
			return at.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

// add records resources by identifier. What is already known is never dropped.
func (s *createState) add(kind, id string) {
	if item := (createdResource{Kind: kind, ID: id}); id != "" && !slices.Contains(s.created, item) {
		s.created = append(s.created, item)
	}
}

// addRead records what the create request itself made on a new server: the
// system disk and, if one was asked for, the random public address. Anything
// else found on the server may have been attached by hand.
func (s *createState) addRead(spec OpsServerSpec, read createdServer) {
	for _, disk := range read.disks {
		if strings.EqualFold(disk.Type, "system") {
			s.add("disk", disk.DiskId)
		}
	}
	if aliECSBandwidth(spec) > 0 {
		for _, ip := range read.instance.PublicIpAddress.IpAddress {
			s.add("ip", ip)
		}
	}
}

// addSystemDisk records the system disk of a server the call made. A failed
// read records nothing.
func (a aliyun) addSystemDisk(ctx context.Context, cred *OpsCredential, region, id string, state *createState) {
	disks, _ := a.disks(ctx, cred, cloudArgs{Region: region, InstanceID: id})
	state.addRead(OpsServerSpec{}, createdServer{disks: disks})
}

// withinPreview refuses a release that would now remove a disk, automatic
// snapshot or public address that its preview did not list.
func (a aliyun) withinPreview(ctx context.Context, cred *OpsCredential, in aliArgs, instance aliInstance, disks []aliDisk) error {
	removed := slices.Clone(instance.PublicIpAddress.IpAddress)
	for _, disk := range disks {
		remove := disk.DeleteWithInstance
		if disk.Type == "system" && in.DeleteDisks != nil {
			remove = *in.DeleteDisks
		}
		if !remove {
			continue
		}
		removed = append(removed, disk.DiskId)
		if !disk.DeleteAutoSnapshot {
			continue
		}
		var response struct {
			Snapshots struct {
				Snapshot []struct{ SnapshotId, SnapshotType string }
			}
		}
		if err := a.rpc(ctx, cred, "ecs", in.Region, "DescribeSnapshots", url.Values{"DiskId": {disk.DiskId}, "PageSize": {"100"}}, &response); err != nil {
			return err
		}
		for _, snapshot := range response.Snapshots.Snapshot {
			if strings.EqualFold(snapshot.SnapshotType, "auto") || strings.EqualFold(snapshot.SnapshotType, "timer") {
				removed = append(removed, snapshot.SnapshotId)
			}
		}
	}
	previewed := reconcileTarget(ctx).Deletes
	for _, id := range removed {
		if !slices.Contains(previewed, id) {
			return ErrAliyunPreviewStale
		}
	}
	return nil
}

type createdServer struct {
	instance aliInstance
	disks    []aliDisk
}

func (s createdServer) addTo(receipt map[string]any, spec OpsServerSpec) {
	if aliECSBandwidth(spec) > 0 {
		if addresses := opsPublicAddresses(s.instance.PublicIpAddress.IpAddress, ""); len(addresses) > 0 {
			receipt["publicIpAddress"] = addresses[0]
		}
	}
	if at := releaseTime(s.instance.AutoReleaseTime); at != "" {
		receipt["releaseAt"] = at
	}
}

// errImage rejects the chosen image, so that the caller knows what to change.
var errImage = fmt.Errorf("%w: image", ErrInput)

// systemDiskOnly refuses an image that brings data disks. They could not be
// told apart from disks attached later, so no release could remove them.
// An image of Alibaba Cloud's own that lists no disks at all is accepted.
func (a aliyun) systemDiskOnly(ctx context.Context, cred *OpsCredential, region, image string) error {
	var response struct {
		Images struct {
			Image []struct {
				ImageID, ImageOwnerAlias string
				DiskDeviceMappings       struct{ DiskDeviceMapping []struct{ Type string } }
			}
		}
	}
	if err := a.rpc(ctx, cred, "ecs", region, "DescribeImages", url.Values{"ImageId": {image}}, &response); err != nil {
		return err
	}
	found := response.Images.Image
	if len(found) != 1 || found[0].ImageID != image {
		return errImage
	}
	disks := found[0].DiskDeviceMappings.DiskDeviceMapping
	for _, disk := range disks {
		if !strings.EqualFold(disk.Type, "system") {
			return errImage
		}
	}
	if len(disks) == 0 && found[0].ImageOwnerAlias != "system" {
		return errImage
	}
	return nil
}

// readCreated reads a new server back. It is complete once its disks and its
// expected address are visible. A missing release time is waited for but does
// not make the result incomplete: the host releases such a server at once.
func (a aliyun) readCreated(ctx context.Context, cred *OpsCredential, region, id string, wantIP, wait bool) (createdServer, bool, error) {
	read, complete := createdServer{instance: aliInstance{InstanceID: id}}, false
	in := cloudArgs{Region: region, InstanceID: id}
	probe := func(ctx context.Context) (bool, error) {
		instance, err := a.instance(ctx, cred, in)
		if errors.Is(err, ErrInstanceMissing) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		read.instance = instance
		disks, err := a.disks(ctx, cred, in)
		if err != nil {
			return false, err
		}
		read.disks = disks
		complete = len(disks) > 0 && (!wantIP ||
			len(opsPublicAddresses(instance.PublicIpAddress.IpAddress, instance.EipAddress.IpAddress)) > 0)
		return complete && releaseTime(instance.AutoReleaseTime) != "", nil
	}
	var err error
	if wait {
		err = aliWait(ctx, probe)
	} else {
		_, err = probe(ctx)
	}
	return read, complete, err
}

// reconcileCreated fills the receipt of a create found by its call tag.
func (a aliyun) reconcileCreated(ctx context.Context, cred *OpsCredential, region, callID string, spec OpsServerSpec, state *createState, receipt map[string]any) bool {
	groups, groupErr := a.describeSecurityGroups(ctx, cred, region, url.Values{"Tag.1.Key": {"kite-call"}, "Tag.1.Value": {callID}})
	for _, group := range groups {
		if group.createdByKite() {
			state.add("security_group", group.SecurityGroupId)
		}
	}
	read, complete, err := a.readCreated(ctx, cred, region, state.instanceID, wantsIP(spec), false)
	state.addRead(spec, read)
	read.addTo(receipt, spec)
	return complete && err == nil && groupErr == nil
}

// stayedMissing reads an instance that was not found twice more. A single empty
// read can be a wrong or lagging answer.
func (a aliyun) stayedMissing(ctx context.Context, cred *OpsCredential, in cloudArgs) (bool, error) {
	reads := 1
	err := aliWait(ctx, func(ctx context.Context) (bool, error) {
		_, err := a.instance(ctx, cred, in)
		if !errors.Is(err, ErrInstanceMissing) {
			return true, err
		}
		reads++
		return reads == 3, nil
	})
	return err == nil && reads == 3, err
}

// releaseRequestedEIP releases the elastic IP the preview froze, which outlives its server.
func (a aliyun) releaseRequestedEIP(ctx context.Context, cred *OpsCredential, in aliArgs, callID string) error {
	if eip := reconcileTarget(ctx).ReleaseEIPID; in.ReleaseEIP != nil && *in.ReleaseEIP && eip != "" {
		return a.releaseEIP(ctx, cred, in.Region, eip, in.InstanceID, callID)
	}
	return nil
}

func (a aliyun) alreadyReleased(ctx context.Context, cred *OpsCredential, in aliArgs, callID string) (json.RawMessage, error) {
	if err := a.releaseRequestedEIP(ctx, cred, in, callID); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"instanceId": in.InstanceID, "alreadyReleased": true})
}

// errPriceUnknown refuses a quote the host could not set a spending limit from.
var errPriceUnknown = &UpstreamError{Status: http.StatusConflict, VendorCode: "server_billing_unknown"}

// maxPerHour is the most the instance can cost per hour under this request.
// Nil means a price it depends on is missing or zero.
func maxPerHour(spec OpsServerSpec, prices OpsServerPrices) *Money {
	most := prices.ComputePerHour
	if spec.Spot != nil {
		regular := positivePrice(prices.onDemandCompute)
		if regular == nil {
			return nil
		}
		most = prices.onDemandCompute
		if limit := positivePrice(spec.Spot.PriceLimit); limit != nil && limit.Cmp(regular) < 0 {
			most = spec.Spot.PriceLimit
		}
	}
	if money := ceilMinor(most, prices.Currency); money != nil && money.AmountMinor > 0 {
		return money
	}
	return nil
}

// traffic is the price of outbound traffic. It is zero only without a public IP.
func (a aliyun) traffic(ctx context.Context, cred *OpsCredential, spec OpsServerSpec, prices OpsServerPrices) (*OpsTraffic, error) {
	unit := prices.EIPTrafficPerGB
	switch spec.PublicIP {
	case "none":
		return &OpsTraffic{UnitPerGB: Money{Currency: prices.Currency}}, nil
	case "ephemeral":
		var quote struct{ PriceInfo struct{ Price aliECSPrice } }
		if err := a.rpc(ctx, cred, "ecs", spec.Region, "DescribePrice", url.Values{"ResourceType": {"bandwidth"},
			"InternetChargeType": {"PayByTraffic"}, "InternetMaxBandwidthOut": {strconv.Itoa(spec.BandwidthMbps)}}, &quote); err != nil {
			return nil, err
		}
		if quote.PriceInfo.Price.Currency != prices.Currency {
			return nil, errPriceUnknown
		}
		unit = quote.PriceInfo.Price.TradePrice
	}
	money := ceilMinor(unit, prices.Currency)
	if money == nil || money.AmountMinor <= 0 {
		return nil, errPriceUnknown
	}
	return &OpsTraffic{UnitPerGB: *money, BandwidthMbps: spec.BandwidthMbps}, nil
}

// ceilMinor rounds up, so a spending limit is never computed from less than the price.
func ceilMinor(value json.Number, currency string) *Money {
	number := positivePrice(value)
	if number == nil || currency == "" {
		return nil
	}
	number.Mul(number, big.NewRat(100, 1))
	whole, remainder := new(big.Int), new(big.Int)
	whole.QuoRem(number.Num(), number.Denom(), remainder)
	if remainder.Sign() > 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return &Money{AmountMinor: whole.Int64(), Currency: currency}
}
