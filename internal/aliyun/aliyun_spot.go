package aliyun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type aliArgs struct {
	cloudArgs
	OpsServerOptions
	EIPID       string   `json:"eipId"`
	ReleaseEIP  *bool    `json:"releaseEip"`
	RealIPCIDRs []string `json:"realIpCidrs"`

	// AutoReleaseAt is kept raw so that a null or empty value is refused
	// instead of being read as absent.
	AutoReleaseAt json.RawMessage `json:"autoReleaseAt"`

	// status is read by the start preview for its hash; callers cannot set it.
	status string
	// diskLevel is the ESSD performance level read by the start preview.
	diskLevel string
}

const aliWebsite = "cloudflare-https"

var ErrAliyunPreviewStale = errors.New("ops_preview_stale")

type aliQuoteKey struct{}

func WithAliyunQuote(ctx context.Context, quote *OpsServerQuote) context.Context {
	if quote == nil {
		return ctx
	}
	return context.WithValue(ctx, aliQuoteKey{}, quote)
}

func aliyunQuoteFrom(ctx context.Context) *OpsServerQuote {
	quote, _ := ctx.Value(aliQuoteKey{}).(*OpsServerQuote)
	return quote
}

type aliSSHCIDRsKey struct{}

// withAliyunSSHCIDRs carries the SSH sources of a preview that has no server quote.
func withAliyunSSHCIDRs(ctx context.Context, cidrs []string) context.Context {
	return context.WithValue(ctx, aliSSHCIDRsKey{}, cidrs)
}

func aliyunSSHCIDRsFrom(ctx context.Context) []string {
	cidrs, _ := ctx.Value(aliSSHCIDRsKey{}).([]string)
	return cidrs
}

type aliEffectKey struct{}

func WithAliyunEffect(ctx context.Context, fields json.RawMessage) context.Context {
	if len(fields) == 0 {
		return ctx
	}
	return context.WithValue(ctx, aliEffectKey{}, fields)
}

func checkAliyunEffect(ctx context.Context, fields []any) error {
	expected, _ := ctx.Value(aliEffectKey{}).(json.RawMessage)
	if len(expected) == 0 {
		return nil
	}
	actual, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	actual, err = canonicalAliyunEffect(actual)
	if err != nil {
		return err
	}
	if !bytes.Equal(expected, actual) {
		return ErrAliyunPreviewStale
	}
	return nil
}

func canonicalAliyunEffect(fields json.RawMessage) (json.RawMessage, error) {
	// Decode objects as maps so struct field order does not affect comparison.
	decoder := json.NewDecoder(bytes.NewReader(fields))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func (in aliArgs) enhanced() bool {
	return in.AutoReleaseAt != nil || in.Spot != nil || in.SystemDiskCategory != "" || in.PublicIP != "" ||
		in.Ingress == aliWebsite || len(in.Tags) > 0 || in.MetadataTokens != "" ||
		in.BandwidthMbps != 0 && in.BandwidthMbps != 5
}

func (in aliArgs) spec() OpsServerSpec {
	return OpsServerSpec{
		OpsServerOptions: in.OpsServerOptions,
		Region:           in.Region, Zone: in.Zone, Image: in.Image, InstanceType: in.InstanceType,
		Name: in.Name, DiskGiB: in.DiskGiB, BandwidthMbps: in.BandwidthMbps, SSHCIDRs: in.SSHCIDRs,
	}
}

func (in aliArgs) validate() error {
	if len(in.SSHCIDRs) > 0 {
		if _, err := aliCIDRs(in.SSHCIDRs, false); err != nil {
			return err
		}
	}
	if in.Ingress != "" && in.Ingress != "ssh-relay" && in.Ingress != aliWebsite ||
		in.PublicIP != "" && !slices.Contains([]string{"none", "ephemeral", "eip"}, in.PublicIP) ||
		in.MetadataTokens != "" && in.MetadataTokens != "required" ||
		in.BandwidthMbps < 0 || in.BandwidthMbps > 100 || len(in.Tags) > 5 {
		return ErrInput
	}
	if in.AutoReleaseAt != nil {
		// Only the format is checked: the time is sent on exactly as given.
		if _, err := time.Parse("2006-01-02T15:04:05Z", in.releaseAt()); err != nil {
			return ErrInput
		}
	}
	for key, value := range in.Tags {
		lower := strings.ToLower(key)
		if key == "" || len(key) > 128 || len(value) > 128 || strings.HasPrefix(lower, "kite-") ||
			strings.HasPrefix(lower, "aliyun") || strings.HasPrefix(lower, "acs:") {
			return ErrInput
		}
	}
	if in.Spot != nil {
		spot := in.Spot
		if !slices.Contains([]string{"SpotAsPriceGo", "SpotWithPriceLimit"}, spot.Strategy) ||
			spot.DurationHours == nil || !slices.Contains([]int{0, 1}, *spot.DurationHours) ||
			!slices.Contains([]string{"Stop", "Terminate"}, spot.Interruption) {
			return ErrInput
		}
		if spot.Strategy == "SpotWithPriceLimit" {
			limit := positivePrice(spot.PriceLimit)
			if limit == nil || limit.Sign() == 0 || !new(big.Rat).Mul(limit, big.NewRat(1000, 1)).IsInt() {
				return ErrInput
			}
		} else if spot.PriceLimit != "" {
			return ErrInput
		}
	}
	return nil
}

func (in aliArgs) releaseAt() string {
	var at string
	_ = json.Unmarshal(in.AutoReleaseAt, &at)
	return at
}

func (a aliyun) cloudflareRanges(ctx context.Context) (*OpsCloudflareRanges, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.cloudflare.com/client/v4/ips", nil)
	if err != nil {
		return nil, err
	}
	// This endpoint is anonymous and must never receive the Alibaba Cloud credential.
	if !a.entry.AllowsHost(req.URL.Hostname()) {
		return nil, ErrInput
	}
	resp, err := a.do(req)
	if err != nil {
		return nil, errUncertainOutcome
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil, errUncertainOutcome
		}
		return nil, &UpstreamError{Status: resp.StatusCode}
	}
	var envelope struct {
		Success bool
		Result  struct {
			IPv4 []string `json:"ipv4_cidrs"`
			ETag string   `json:"etag"`
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if err != nil || len(body) > responseLimit || json.Unmarshal(body, &envelope) != nil {
		return nil, errUncertainOutcome
	}
	if !envelope.Success {
		return nil, errBadReply
	}
	cidrs, err := aliCIDRs(envelope.Result.IPv4, true)
	if err != nil || len(cidrs) == 0 {
		return nil, errBadReply
	}
	raw, _ := json.Marshal(cidrs)
	digest := sha256.Sum256(raw)
	etag := envelope.Result.ETag
	if etag == "" {
		etag = resp.Header.Get("ETag")
	}
	return &OpsCloudflareRanges{IPv4: cidrs, ETag: etag, SHA256: hex.EncodeToString(digest[:])}, nil
}

func (a aliyun) chooseSpotZone(ctx context.Context, cred *OpsCredential, spec OpsServerSpec) (string, *float64, error) {
	candidates := map[string]bool{}
	if spec.Zone == "" {
		var stock struct {
			AvailableZones struct {
				AvailableZone []struct {
					ZoneID, StatusCategory string
					AvailableResources     struct {
						AvailableResource []struct {
							SupportedResources struct {
								SupportedResource []struct{ Value, StatusCategory string }
							}
						}
					}
				}
			}
		}
		params := url.Values{
			"DestinationResource": {"InstanceType"}, "InstanceType": {spec.InstanceType},
			"InstanceChargeType": {"PostPaid"}, "IoOptimized": {"optimized"}, "SpotStrategy": {spec.Spot.Strategy},
			"SpotDuration": {strconv.Itoa(*spec.Spot.DurationHours)},
		}
		if err := a.rpc(ctx, cred, "ecs", spec.Region, "DescribeAvailableResource", params, &stock); err != nil {
			return "", nil, err
		}
		for _, zone := range stock.AvailableZones.AvailableZone {
			if zone.StatusCategory != "WithStock" || !validRegion(zone.ZoneID) {
				continue
			}
			for _, resource := range zone.AvailableResources.AvailableResource {
				for _, item := range resource.SupportedResources.SupportedResource {
					if item.Value == spec.InstanceType && item.StatusCategory == "WithStock" {
						candidates[zone.ZoneID] = true
					}
				}
			}
		}
		if len(candidates) == 0 {
			return "", nil, &UpstreamError{Status: http.StatusConflict, VendorCode: "server_sold_out"}
		}
	} else {
		candidates[spec.Zone] = true
	}
	var advice struct {
		AvailableSpotZones struct {
			AvailableSpotZone []struct {
				ZoneID                 string
				AvailableSpotResources struct {
					AvailableSpotResource []struct {
						InstanceType     string
						InterruptionRate *float64
					}
				}
			}
		}
	}
	params := url.Values{"InstanceTypes.1": {spec.InstanceType}}
	if spec.Zone != "" {
		params.Set("ZoneId", spec.Zone)
	}
	if err := a.rpc(ctx, cred, "ecs", spec.Region, "DescribeSpotAdvice", params, &advice); err != nil {
		return "", nil, err
	}
	best := ""
	var rate *float64
	for _, zone := range advice.AvailableSpotZones.AvailableSpotZone {
		if !candidates[zone.ZoneID] {
			continue
		}
		for _, item := range zone.AvailableSpotResources.AvailableSpotResource {
			current := item.InterruptionRate
			if item.InstanceType == spec.InstanceType && current != nil && *current >= 0 && *current <= 100 &&
				(rate == nil || *current < *rate || *current == *rate && zone.ZoneID < best) {
				best, rate = zone.ZoneID, current
			}
		}
	}
	if rate == nil {
		return "", nil, errBadReply
	}
	return best, rate, nil
}

type aliECSPrice struct {
	TradePrice  json.Number
	Currency    string
	DetailInfos struct {
		DetailInfo []struct {
			Resource   string
			TradePrice aliAmount
		}
	}
	marketImage aliAmount
}

// aliAmount keeps a price as sent, so that one that is not a number can be told
// from one that is missing.
type aliAmount string

func (a *aliAmount) UnmarshalJSON(raw []byte) error {
	if string(raw) != "null" {
		*a = aliAmount(strings.Trim(string(raw), `"`))
	}
	return nil
}

// charged reports an amount above zero, or one that cannot be read.
func (a aliAmount) charged() bool {
	price := positivePrice(json.Number(a))
	return a != "" && (price == nil || price.Sign() > 0)
}

// otherCharges reports a cost besides compute and the system disk, such as a
// paid image. Bandwidth is not one: prices are asked with PayByTraffic, so that
// item is the traffic price rather than an hourly charge.
func (p aliECSPrice) otherCharges() bool {
	for _, detail := range p.DetailInfos.DetailInfo {
		if !slices.Contains([]string{"instanceType", "systemDisk", "bandwidth"}, detail.Resource) && detail.TradePrice.charged() {
			return true
		}
	}
	return p.marketImage.charged()
}

func (a aliyun) ecsPrice(ctx context.Context, cred *OpsCredential, spec OpsServerSpec, spot bool) (aliECSPrice, error) {
	params := url.Values{"InstanceType": {spec.InstanceType}, "ImageId": {spec.Image}, "ZoneId": {spec.Zone},
		"PriceUnit": {"Hour"}, "Amount": {"1"}, "InternetChargeType": {"PayByTraffic"},
		"InternetMaxBandwidthOut": {strconv.Itoa(aliECSBandwidth(spec))}, "SystemDisk.Size": {strconv.Itoa(spec.DiskGiB)}}
	if spec.SystemDiskCategory != "" {
		params.Set("SystemDisk.Category", spec.SystemDiskCategory)
	}
	if spec.SystemDiskPerformanceLevel != "" {
		params.Set("SystemDisk.PerformanceLevel", spec.SystemDiskPerformanceLevel)
	}
	if spot {
		setAliSpot(params, spec.Spot, false)
	}
	var quote struct {
		PriceInfo struct {
			Price        aliECSPrice
			RelatedPrice struct {
				MarketplaceImagePrice struct{ TradePrice aliAmount }
			}
		}
	}
	err := a.rpc(ctx, cred, "ecs", spec.Region, "DescribePrice", params, &quote)
	quote.PriceInfo.Price.marketImage = quote.PriceInfo.RelatedPrice.MarketplaceImagePrice.TradePrice
	return quote.PriceInfo.Price, err
}

func setAliSpot(params url.Values, spot *OpsSpotOptions, create bool) {
	if spot == nil {
		return
	}
	params.Set("SpotStrategy", spot.Strategy)
	params.Set("SpotDuration", strconv.Itoa(*spot.DurationHours))
	if spot.PriceLimit != "" {
		params.Set("SpotPriceLimit", string(spot.PriceLimit))
	}
	if create {
		params.Set("SpotInterruptionBehavior", spot.Interruption)
	}
}

func aliECSBandwidth(spec OpsServerSpec) int {
	if spec.PublicIP == "none" || spec.PublicIP == "eip" {
		return 0
	}
	return spec.BandwidthMbps
}

func aliTags(params url.Values, tags map[string]string, start int) {
	for i, key := range slices.Sorted(maps.Keys(tags)) {
		prefix := "Tag." + strconv.Itoa(start+i) + "."
		params.Set(prefix+"Key", key)
		params.Set(prefix+"Value", tags[key])
	}
}

func positivePrice(value json.Number) *big.Rat {
	price, ok := new(big.Rat).SetString(string(value))
	if !ok || price.Sign() < 0 {
		return nil
	}
	return price
}

func aliPriceCeiling(compute *big.Rat) json.Number {
	scaled := new(big.Rat).Mul(compute, big.NewRat(1200, 1))
	whole, remainder := new(big.Int), new(big.Int)
	whole.QuoRem(scaled.Num(), scaled.Denom(), remainder)
	if remainder.Sign() > 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return json.Number(new(big.Rat).SetFrac(whole, big.NewInt(1000)).FloatString(3))
}

func (a aliyun) detailedPrices(ctx context.Context, cred *OpsCredential, spec OpsServerSpec, rate *float64) (OpsServerPrices, json.Number, error) {
	prices := OpsServerPrices{InterruptionRate: rate}
	actual, err := a.ecsPrice(ctx, cred, spec, spec.Spot != nil)
	if err != nil {
		return prices, "", err
	}
	prices.Currency, prices.OnDemandPerHour = actual.Currency, actual.TradePrice
	prices.otherCharges = actual.otherCharges()
	for _, detail := range actual.DetailInfos.DetailInfo {
		switch detail.Resource {
		case "instanceType":
			prices.ComputePerHour = json.Number(detail.TradePrice)
		case "systemDisk":
			prices.DiskPerHour = json.Number(detail.TradePrice)
		}
	}
	if prices.Currency == "" || positivePrice(actual.TradePrice) == nil ||
		positivePrice(prices.DiskPerHour) == nil || positivePrice(prices.ComputePerHour) == nil {
		return prices, "", errBadReply
	}
	if spec.Spot != nil {
		regular, err := a.ecsPrice(ctx, cred, spec, false)
		if err != nil {
			return prices, "", err
		}
		if regular.Currency != actual.Currency || positivePrice(regular.TradePrice) == nil {
			return prices, "", errBadReply
		}
		prices.OnDemandPerHour = regular.TradePrice
		for _, detail := range regular.DetailInfos.DetailInfo {
			if detail.Resource == "instanceType" {
				prices.onDemandCompute = json.Number(detail.TradePrice)
			}
		}
	}
	if spec.PublicIP == "eip" {
		if err := a.eipPrices(ctx, cred, spec, &prices); err != nil {
			return prices, "", err
		}
	}
	return prices, actual.TradePrice, nil
}

func opsLocalized(key string, params map[string]any) LocalText {
	return LocalText{ZH: text("zh", key, params), EN: text("en", key, params)}
}

func aliQuoteLines(quote OpsServerQuote, start bool) []LocalText {
	p := quote.Prices
	lines := make([]LocalText, 0, 12)
	add := func(key string, amount json.Number) {
		if n := positivePrice(amount); n != nil {
			lines = append(lines, opsLocalized(key, map[string]any{"price": p.Currency + " " + n.FloatString(4)}))
		}
	}
	compute, disk := "ops.price.compute", "ops.price.disk"
	if start {
		compute, disk = "ops.price.start_compute", "ops.price.running_disk"
	}
	add(compute, p.ComputePerHour)
	add(disk, p.DiskPerHour)
	add("ops.price.eip_bound", p.EIPBoundPerHour)
	add("ops.price.eip_idle", p.EIPIdlePerHour)
	add("ops.price.traffic", p.EIPTrafficPerGB)
	add("ops.price.on_demand", p.OnDemandPerHour)
	if p.EIPIdlePerHour != "" {
		lines = append(lines, opsLocalized("ops.price.eip_stopped", nil))
	}
	if quote.Spec.Spot != nil {
		add("ops.price.spot_ceiling", quote.PriceCeiling)
		notice := "ops.price.spot_stop"
		if quote.Spec.Spot.Interruption == "Terminate" {
			notice = "ops.price.spot_terminate"
		}
		lines = append(lines, opsLocalized(notice, nil))
		if p.InterruptionRate != nil {
			lines = append(lines, opsLocalized("ops.price.spot_rate", map[string]any{"rate": fmt.Sprintf("%.2f%%", *p.InterruptionRate)}))
		}
	}
	if quote.Spec.Ingress == aliWebsite && !start {
		lines = append(lines, opsLocalized("ops.price.rebuild", nil))
		ranges := 0
		if quote.Spec.Cloudflare != nil {
			ranges = len(quote.Spec.Cloudflare.IPv4)
		}
		lines = append(lines, opsLocalized("ops.price.website_https", map[string]any{"count": ranges}))
		if len(quote.Spec.SSHCIDRs) == 0 {
			lines = append(lines, opsLocalized("ops.price.website_no_ssh", nil))
		}
	}
	if !start && len(quote.Spec.SSHCIDRs) > 0 {
		lines = append(lines, opsLocalized("ops.preview.ssh_sources", map[string]any{"sources": strings.Join(quote.Spec.SSHCIDRs, ", ")}))
	}
	return lines
}

func (a aliyun) enhancedQuote(ctx context.Context, cred *OpsCredential, in aliArgs, start bool) (json.RawMessage, error) {
	// a is a copy, so reading the vendor's clock from replies stays in this call.
	var vendorTime string
	if in.AutoReleaseAt != nil {
		send := a.do
		a.do = func(req *http.Request) (*http.Response, error) {
			resp, err := send(req)
			if err == nil && strings.HasSuffix(req.URL.Hostname(), ".aliyuncs.com") {
				if at, parseErr := http.ParseTime(resp.Header.Get("Date")); parseErr == nil {
					vendorTime = at.UTC().Format(time.RFC3339)
				}
			}
			return resp, err
		}
	}
	frozen := aliyunQuoteFrom(ctx)
	spec := in.spec()
	if start {
		spec.InstanceID, spec.SystemDiskPerformanceLevel = in.InstanceID, in.diskLevel
	}
	if frozen != nil && !start {
		spec = frozen.Spec
	}
	if spec.InstanceType == "" || spec.DiskGiB <= 0 || !validRegion(spec.Region) {
		return nil, ErrInput
	}
	if len(spec.SSHCIDRs) > 0 {
		cidrs, err := aliCIDRs(spec.SSHCIDRs, false)
		if err != nil {
			return nil, err
		}
		spec.SSHCIDRs = cidrs
	}
	if !start {
		if spec.BandwidthMbps == 0 {
			spec.BandwidthMbps = 5
		}
		if spec.SystemDiskCategory == "" {
			spec.SystemDiskCategory = "cloud_efficiency"
		}
		if spec.PublicIP == "" {
			spec.PublicIP = "ephemeral"
		}
		if spec.Ingress == aliWebsite && spec.MetadataTokens == "" {
			spec.MetadataTokens = "required"
		}
	}
	if spec.Image == "" {
		var images struct {
			Images struct{ Image []struct{ ImageId string } }
		}
		if err := a.rpc(ctx, cred, "ecs", spec.Region, "DescribeImages", url.Values{
			"ImageFamily": {"acs:ubuntu_24_04_x64"}, "ImageOwnerAlias": {"system"}, "PageSize": {"10"},
		}, &images); err != nil {
			return nil, err
		}
		if len(images.Images.Image) == 0 {
			return nil, &UpstreamError{Status: http.StatusConflict, VendorCode: "server_sold_out"}
		}
		spec.Image = images.Images.Image[0].ImageId
	}
	if in.AutoReleaseAt != nil && !start {
		if err := a.systemDiskOnly(ctx, cred, spec.Region, spec.Image); err != nil {
			return nil, err
		}
	}
	var rate *float64
	if spec.Spot != nil {
		var err error
		spec.Zone, rate, err = a.chooseSpotZone(ctx, cred, spec)
		if err != nil {
			return nil, err
		}
	} else if spec.Zone == "" {
		var available struct {
			AvailableZones struct{ AvailableZone []struct{ ZoneId string } }
		}
		if err := a.rpc(ctx, cred, "ecs", spec.Region, "DescribeAvailableResource", url.Values{
			"DestinationResource": {"InstanceType"}, "InstanceType": {spec.InstanceType}, "InstanceChargeType": {"PostPaid"}, "IoOptimized": {"optimized"},
		}, &available); err != nil {
			return nil, err
		}
		if len(available.AvailableZones.AvailableZone) == 0 {
			return nil, &UpstreamError{Status: http.StatusConflict, VendorCode: "server_sold_out"}
		}
		spec.Zone = available.AvailableZones.AvailableZone[0].ZoneId
	}
	if spec.Ingress == aliWebsite {
		live, err := a.cloudflareRanges(ctx)
		if err != nil {
			return nil, err
		}
		if spec.Cloudflare != nil {
			if spec.Cloudflare.SHA256 != live.SHA256 {
				return nil, ErrAliyunPreviewStale
			}
		} else {
			spec.Cloudflare = live
		}
	}
	prices, total, err := a.detailedPrices(ctx, cred, spec, rate)
	if err != nil {
		return nil, err
	}
	// The start card shows compute only, so any other charge would be left out.
	if start && prices.otherCharges {
		return nil, errPriceUnknown
	}
	quote := OpsServerQuote{Spec: spec, Prices: prices}
	if spec.Spot != nil {
		quote.PriceCeiling = aliPriceCeiling(positivePrice(prices.ComputePerHour))
	}
	if frozen != nil {
		quote.PriceCeiling = frozen.PriceCeiling
		if !aliQuoteStillValid(*frozen, quote) {
			return nil, ErrAliyunPreviewStale
		}
	}
	label := "ops.preview.create_server"
	if start {
		label = "ops.preview.start_server"
	}
	estimate := moneyMinor(total, 730, prices.Currency)
	if start {
		total = prices.ComputePerHour
		estimate = nil
	}
	unit := moneyMinor(total, 1, prices.Currency)
	if unit == nil {
		return nil, errBadReply
	}
	cost := &OpsQuote{Unit: *unit, Per: "hour", MonthlyEstimate: estimate}
	if in.AutoReleaseAt != nil && !start {
		cost.MaxPerHour, cost.VendorTime = maxPerHour(spec, prices), vendorTime
		if disk := positivePrice(prices.DiskPerHour); cost.MaxPerHour == nil || disk == nil || disk.Sign() == 0 {
			return nil, errPriceUnknown
		}
		if cost.Traffic, err = a.traffic(ctx, cred, spec, prices); err != nil {
			return nil, err
		}
	}
	lines, hashFields := aliQuoteLines(quote, start), []any{spec, quote.PriceCeiling}
	if start {
		// Name the server first, and expire the card if its state changes.
		target := spec.InstanceID + " · " + spec.Region
		if spec.Name != "" {
			target = spec.Name + " · " + target
		}
		lines = append([]LocalText{{ZH: target, EN: target}}, lines...)
		hashFields = append(hashFields, in.status)
	}
	view := struct {
		OpsPreview
		HashFields  []any          `json:"hashFields"`
		Spec        OpsServerSpec  `json:"spec"`
		ServerQuote OpsServerQuote `json:"serverQuote"`
	}{
		OpsPreview: OpsPreview{
			Summary: LocalText{ZH: text("zh", label, nil), EN: text("en", label, nil)},
			Lines:   lines,
			Quote:   cost,
		},
		HashFields: hashFields, Spec: spec, ServerQuote: quote,
	}
	return json.Marshal(view)
}

func aliQuoteStillValid(frozen, current OpsServerQuote) bool {
	before, _ := json.Marshal(frozen.Spec)
	after, _ := json.Marshal(current.Spec)
	if string(before) != string(after) {
		return false
	}
	f, c := frozen.Prices, current.Prices
	if f.Currency != c.Currency || !sameAliPrice(f.DiskPerHour, c.DiskPerHour) ||
		!sameAliPrice(f.EIPBoundPerHour, c.EIPBoundPerHour) || !sameAliPrice(f.EIPIdlePerHour, c.EIPIdlePerHour) ||
		!sameAliPrice(f.EIPTrafficPerGB, c.EIPTrafficPerGB) {
		return false
	}
	if frozen.Spec.Spot == nil {
		return sameAliPrice(f.ComputePerHour, c.ComputePerHour)
	}
	limit := positivePrice(frozen.PriceCeiling)
	return limit != nil && positivePrice(c.ComputePerHour).Cmp(limit) <= 0
}

func sameAliPrice(a, b json.Number) bool {
	if a == "" || b == "" {
		return a == b
	}
	x, y := positivePrice(a), positivePrice(b)
	return x != nil && y != nil && x.Cmp(y) == 0
}

func (a aliyun) eipPrices(ctx context.Context, cred *OpsCredential, spec OpsServerSpec, prices *OpsServerPrices) error {
	modules := []struct {
		code, binding string
		result        *json.Number
	}{
		{"InternetChargeType", "", &prices.EIPTrafficPerGB},
		{"InstanceRent", "BINDED", &prices.EIPBoundPerHour},
		{"InstanceRent", "UNBIND", &prices.EIPIdlePerHour},
	}
	for _, module := range modules {
		region := spec.Region
		if region == "us-west-1" {
			region = "us-west-ot7-a01"
		}
		config, priceType := "Region:"+region+",ISP:BGP,netmode:public,InternetChargeType:1", "Usage"
		if module.binding != "" {
			config, priceType = "Region:"+region+",ISP:BGP,BindedECS:"+module.binding+",InstanceRent:1", "Hour"
		}
		var bill struct {
			Data struct {
				Currency      string
				ModuleDetails struct {
					ModuleDetail []struct {
						ModuleCode        string
						CostAfterDiscount json.Number
					}
				}
			}
		}
		params := url.Values{"ProductCode": {"eip"}, "SubscriptionType": {"PayAsYouGo"},
			"Region": {spec.Region}, "ModuleList.1.ModuleCode": {module.code}, "ModuleList.1.Config": {config}, "ModuleList.1.PriceType": {priceType}}
		if err := a.rpc(ctx, cred, "bss", "", "GetPayAsYouGoPrice", params, &bill); err != nil {
			return err
		}
		if bill.Data.Currency != "" && bill.Data.Currency != prices.Currency {
			return errBadReply
		}
		for _, row := range bill.Data.ModuleDetails.ModuleDetail {
			if row.ModuleCode == module.code {
				*module.result = row.CostAfterDiscount
			}
		}
		if positivePrice(*module.result) == nil {
			return errBadReply
		}
	}
	return nil
}
