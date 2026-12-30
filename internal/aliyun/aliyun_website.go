package aliyun

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type aliWebsiteRule struct {
	Port, CIDR string
}

type aliWebsitePermission struct {
	Direction, IpProtocol, PortRange, Policy, SourceCidrIp, Ipv6SourceCidrIp, DestCidrIp,
	Ipv6DestCidrIp, SourceGroupId, DestGroupId, SourcePrefixListId, DestPrefixListId string
}

var aliIPv4MappedPrefix = netip.MustParsePrefix("::ffff:0.0.0.0/96")

type aliIPRange struct {
	lo, hi *big.Int
}

func aliCIDRs(values []string, ipv4Only bool) ([]string, error) {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	var ipv4, ipv6 []aliIPRange
	for _, cidr := range values {
		prefix, err := netip.ParsePrefix(cidr)
		if err != nil || prefix.Bits() == 0 || ipv4Only && !prefix.Addr().Is4() {
			return nil, ErrInput
		}
		masked := prefix.Masked()
		if prefix.Addr().Is4In6() || masked.Addr().Is6() && masked.Overlaps(aliIPv4MappedPrefix) {
			return nil, ErrInput
		}
		text := masked.String()
		if seen[text] {
			continue
		}
		seen[text] = true
		result = append(result, text)
		r := aliPrefixRange(masked)
		if masked.Addr().Is4() {
			ipv4 = append(ipv4, r)
		} else {
			ipv6 = append(ipv6, r)
		}
	}
	if aliCoversWholeSpace(ipv4, 32) || aliCoversWholeSpace(ipv6, 128) {
		return nil, ErrInput
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

func aliPrefixRange(prefix netip.Prefix) aliIPRange {
	addr := prefix.Addr()
	var raw []byte
	totalBits := 128
	if addr.Is4() {
		bytes := addr.As4()
		raw = bytes[:]
		totalBits = 32
	} else {
		bytes := addr.As16()
		raw = bytes[:]
	}
	lo := new(big.Int).SetBytes(raw)
	size := new(big.Int).Lsh(big.NewInt(1), uint(totalBits-prefix.Bits()))
	hi := new(big.Int).Add(lo, size)
	hi.Sub(hi, big.NewInt(1))
	return aliIPRange{lo: lo, hi: hi}
}

func aliCoversWholeSpace(ranges []aliIPRange, bits int) bool {
	if len(ranges) == 0 {
		return false
	}
	slices.SortFunc(ranges, func(a, b aliIPRange) int { return a.lo.Cmp(b.lo) })
	maximum := new(big.Int).Lsh(big.NewInt(1), uint(bits))
	maximum.Sub(maximum, big.NewInt(1))
	one := big.NewInt(1)
	mergedLo := new(big.Int).Set(ranges[0].lo)
	mergedHi := new(big.Int).Set(ranges[0].hi)
	for _, r := range ranges[1:] {
		next := new(big.Int).Add(mergedHi, one)
		if r.lo.Cmp(next) <= 0 {
			if r.hi.Cmp(mergedHi) > 0 {
				mergedHi.Set(r.hi)
			}
			continue
		}
		if mergedLo.Sign() == 0 && mergedHi.Cmp(maximum) == 0 {
			return true
		}
		mergedLo.Set(r.lo)
		mergedHi.Set(r.hi)
	}
	return mergedLo.Sign() == 0 && mergedHi.Cmp(maximum) == 0
}

func aliWebsiteRules(ssh, https []string) []aliWebsiteRule {
	rules := make([]aliWebsiteRule, 0, len(ssh)+len(https))
	for _, ip := range ssh {
		rules = append(rules, aliWebsiteRule{"22/22", ip})
	}
	for _, ip := range https {
		rules = append(rules, aliWebsiteRule{"443/443", ip})
	}
	return rules
}

func aliSortWebsiteRules(rules []aliWebsiteRule) {
	slices.SortFunc(rules, func(a, b aliWebsiteRule) int {
		if a.Port != b.Port {
			return strings.Compare(a.Port, b.Port)
		}
		return strings.Compare(a.CIDR, b.CIDR)
	})
}

func aliProfileTags(callID string) url.Values {
	tags := url.Values{"Tag.1.Key": {"kite-managed"}, "Tag.1.Value": {"1"},
		"Tag.2.Key": {"kite-profile"}, "Tag.2.Value": {aliWebsite}}
	if callID != "" {
		tags.Set("Tag.3.Key", "kite-call")
		tags.Set("Tag.3.Value", callID)
	}
	return tags
}

func (a aliyun) websiteGroupRules(ctx context.Context, cred *OpsCredential, region, group string) ([]aliWebsiteRule, error) {
	var out struct {
		NextToken, InnerAccessPolicy string
		Permissions                  struct{ Permission []aliWebsitePermission }
	}
	if err := a.rpc(ctx, cred, "ecs", region, "DescribeSecurityGroupAttribute",
		url.Values{"SecurityGroupId": {group}, "Direction": {"ingress"}, "MaxResults": {"100"}}, &out); err != nil {
		return nil, err
	}
	if out.NextToken != "" || !strings.EqualFold(out.InnerAccessPolicy, "Drop") {
		return nil, ErrAliyunPreviewStale
	}
	rules := make([]aliWebsiteRule, 0, len(out.Permissions.Permission))
	for _, row := range out.Permissions.Permission {
		if !strings.EqualFold(row.Direction, "ingress") || !strings.EqualFold(row.IpProtocol, "tcp") ||
			!strings.EqualFold(row.Policy, "accept") || row.SourceCidrIp != "" && row.Ipv6SourceCidrIp != "" ||
			row.DestCidrIp != "" || row.Ipv6DestCidrIp != "" || row.SourceGroupId != "" ||
			row.DestGroupId != "" || row.SourcePrefixListId != "" || row.DestPrefixListId != "" ||
			row.PortRange != "22/22" && row.PortRange != "443/443" {
			return nil, ErrAliyunPreviewStale
		}
		cidr := row.SourceCidrIp
		if cidr == "" {
			cidr = row.Ipv6SourceCidrIp
		}
		parsed, err := aliCIDRs([]string{cidr}, row.PortRange == "443/443")
		if err != nil {
			return nil, ErrAliyunPreviewStale
		}
		rules = append(rules, aliWebsiteRule{row.PortRange, parsed[0]})
	}
	aliSortWebsiteRules(rules)
	return rules, nil
}

func (a aliyun) writeWebsiteRules(ctx context.Context, cred *OpsCredential, region, group, action string, rules []aliWebsiteRule) error {
	if len(rules) == 0 {
		return nil
	}
	params := url.Values{"SecurityGroupId": {group}}
	for i, rule := range rules {
		prefix := "Permissions." + strconv.Itoa(i+1) + "."
		params.Set(prefix+"IpProtocol", "tcp")
		params.Set(prefix+"PortRange", rule.Port)
		params.Set(prefix+"Policy", "accept")
		field := "SourceCidrIp"
		if strings.Contains(rule.CIDR, ":") {
			field = "Ipv6SourceCidrIp"
		}
		params.Set(prefix+field, rule.CIDR)
	}
	return a.rpc(ctx, cred, "ecs", region, action, params, nil)
}

func (a aliyun) ensureWebsiteNetwork(ctx context.Context, cred *OpsCredential, spec OpsServerSpec, callID string) (network cloudNetwork, failure error) {
	if spec.Cloudflare == nil || spec.Zone == "" || callID == "" || len(spec.Cloudflare.IPv4) == 0 {
		return network, ErrInput
	}
	ssh, err := aliCIDRs(spec.SSHCIDRs, false)
	if err != nil {
		return network, err
	}
	network.Zone = spec.Zone
	defer func() {
		if failure != nil {
			failure = withCleanupFailure(failure, a.cleanupNetwork(ctx, cred, spec.Region, network))
		}
	}()
	var vpcs struct {
		Vpcs struct {
			Vpc []struct{ VpcId, Status string }
		}
		TotalCount int
	}
	params := aliProfileTags("")
	params.Set("PageSize", "50")
	if err := a.rpc(ctx, cred, "vpc", spec.Region, "DescribeVpcs", params, &vpcs); err != nil {
		return network, err
	}
	if len(vpcs.Vpcs.Vpc) > 1 || vpcs.TotalCount > 1 {
		return network, ErrAliyunPreviewStale
	}
	vpcStatus := ""
	if len(vpcs.Vpcs.Vpc) == 1 {
		network.VpcID, vpcStatus = vpcs.Vpcs.Vpc[0].VpcId, vpcs.Vpcs.Vpc[0].Status
	} else {
		var vpc struct{ VpcId string }
		params := aliProfileTags(callID)
		params.Set("VpcName", "kite-servers-cf-https")
		params.Set("CidrBlock", "192.168.0.0/16")
		params.Set("ClientToken", clientToken(callID, "vpc"))
		if err := a.rpc(ctx, cred, "vpc", spec.Region, "CreateVpc", params, &vpc); err != nil {
			return network, err
		}
		network.VpcID, network.CreatedVpc = vpc.VpcId, true
	}
	if network.VpcID == "" {
		return network, atStage("CreateVpc", errBadReply)
	}
	if network.CreatedVpc || vpcStatus != "" && !strings.EqualFold(vpcStatus, "Available") {
		if err := a.waitVPC(ctx, cred, spec.Region, network.VpcID); err != nil {
			return network, atStage("CreateVpc", err)
		}
	}
	var switches struct {
		TotalCount int
		VSwitches  struct {
			VSwitch []struct{ VSwitchId, ZoneId, CidrBlock, Status string }
		}
	}
	params = aliProfileTags("")
	params.Set("VpcId", network.VpcID)
	params.Set("PageSize", "50")
	if err := a.rpc(ctx, cred, "vpc", spec.Region, "DescribeVSwitches", params, &switches); err != nil {
		return network, err
	}
	if switches.TotalCount > len(switches.VSwitches.VSwitch) {
		return network, errBadReply
	}
	used := make(map[string]bool)
	swStatus := ""
	for _, subnet := range switches.VSwitches.VSwitch {
		used[subnet.CidrBlock] = true
		if subnet.ZoneId == spec.Zone {
			if network.SubnetID != "" {
				return network, ErrAliyunPreviewStale
			}
			network.SubnetID, swStatus = subnet.VSwitchId, subnet.Status
		}
	}
	if network.SubnetID == "" {
		var subnet struct{ VSwitchId string }
		params := aliProfileTags(callID)
		params.Set("VpcId", network.VpcID)
		params.Set("ZoneId", spec.Zone)
		for i := range 256 {
			cidr := "192.168." + strconv.Itoa(i) + ".0/24"
			if !used[cidr] {
				params.Set("CidrBlock", cidr)
				break
			}
		}
		if params.Get("CidrBlock") == "" {
			return network, errBadReply
		}
		params.Set("VSwitchName", "kite-servers-cf-https")
		params.Set("ClientToken", clientToken(callID, "vswitch"))
		if err := a.rpc(ctx, cred, "vpc", spec.Region, "CreateVSwitch", params, &subnet); err != nil {
			return network, err
		}
		network.SubnetID, network.CreatedSubnet, swStatus = subnet.VSwitchId, true, ""
	}
	if network.SubnetID == "" {
		return network, atStage("CreateVSwitch", errBadReply)
	}
	if network.CreatedSubnet || swStatus != "" && !strings.EqualFold(swStatus, "Available") {
		if err := a.waitVSwitch(ctx, cred, spec.Region, network.SubnetID); err != nil {
			return network, atStage("CreateVSwitch", err)
		}
	}
	want := aliWebsiteRules(ssh, spec.Cloudflare.IPv4)
	params = aliProfileTags("")
	params.Set("VpcId", network.VpcID)
	params.Set("MaxResults", "100")
	groups, err := a.describeSecurityGroups(ctx, cred, spec.Region, params)
	if err != nil {
		return network, err
	}
	for _, group := range groups {
		if !group.createdByKite() || group.profile() != aliWebsite {
			continue
		}
		rules, err := a.websiteGroupRules(ctx, cred, spec.Region, group.SecurityGroupId)
		if err == ErrAliyunPreviewStale {
			continue
		}
		if err != nil {
			return network, err
		}
		if slices.Equal(rules, want) {
			network.SecurityGroupID = group.SecurityGroupId
			return network, nil
		}
	}
	var group struct{ SecurityGroupId string }
	params = aliProfileTags(callID)
	params.Set("VpcId", network.VpcID)
	params.Set("SecurityGroupName", "kite-servers-cf-https")
	params.Set("ClientToken", clientToken(callID, "security-group"))
	if err := a.rpc(ctx, cred, "ecs", spec.Region, "CreateSecurityGroup", params, &group); err != nil {
		return network, err
	}
	network.SecurityGroupID, network.CreatedGroup = group.SecurityGroupId, true
	if network.SecurityGroupID == "" {
		return network, atStage("CreateSecurityGroup", errBadReply)
	}
	if err := a.rpc(ctx, cred, "ecs", spec.Region, "ModifySecurityGroupPolicy",
		url.Values{"SecurityGroupId": {group.SecurityGroupId}, "InnerAccessPolicy": {"Drop"}, "ClientToken": {clientToken(callID, "security-group-policy")}}, nil); err != nil {
		return network, err
	}
	if err := a.writeWebsiteRules(ctx, cred, spec.Region, group.SecurityGroupId, "AuthorizeSecurityGroup", want); err != nil {
		return network, err
	}
	// The rule readback can lag behind AuthorizeSecurityGroup; wait for it to settle.
	err = aliWaitFor(ctx, 10*time.Second, 500*time.Millisecond, func(attempt context.Context) (bool, error) {
		got, err := a.websiteGroupRules(attempt, cred, spec.Region, group.SecurityGroupId)
		if errors.Is(err, ErrAliyunPreviewStale) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return slices.Equal(got, want), nil
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return network, ErrAliyunPreviewStale
		}
		return network, err
	}
	return network, nil
}

func (a aliyun) ingressProfile(ctx context.Context, cred *OpsCredential, in aliArgs, tool string) (json.RawMessage, error) {
	if in.InstanceID == "" {
		return nil, ErrInput
	}
	instance, err := a.instance(ctx, cred, in.cloudArgs)
	if err != nil {
		return nil, err
	}
	ref := instance.SecurityGroupIds.SecurityGroupId
	if len(ref) != 1 {
		return nil, ErrInput
	}
	groups, err := a.describeSecurityGroups(ctx, cred, in.Region, url.Values{"SecurityGroupId": {ref[0]}})
	if err != nil {
		return nil, err
	}
	if len(groups) != 1 || groups[0].SecurityGroupId != ref[0] || !groups[0].createdByKite() || groups[0].profile() != aliWebsite {
		return nil, ErrInput
	}
	live, err := a.cloudflareRanges(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := a.websiteGroupRules(ctx, cred, in.Region, ref[0])
	if err != nil {
		return nil, err
	}
	var https []string
	for _, row := range rules {
		if row.Port == "443/443" {
			https = append(https, row.CIDR)
		}
	}
	realIPState := "unverified"
	if len(in.RealIPCIDRs) > 0 {
		realIPs, err := aliCIDRs(in.RealIPCIDRs, true)
		if err != nil {
			return nil, err
		}
		realIPState = "different"
		if slices.Equal(realIPs, live.IPv4) {
			realIPState = "matches"
		}
	}
	result := map[string]any{"instanceId": in.InstanceID, "securityGroupId": ref[0], "source": live,
		"securityGroupMatches": slices.Equal(https, live.IPv4), "nginxRealIP": realIPState}
	fields := []any{ref[0], rules, live.SHA256}
	if tool == "preview_sync_ingress_profile" {
		server := instance.InstanceName
		if server == "" {
			server = in.InstanceID
		}
		add, remove := aliWebsiteHTTPSDiff(https, live.IPv4)
		lines := []LocalText{opsLocalized("ops.ingress.target", map[string]any{"server": server, "region": in.Region})}
		if len(add) > 0 {
			lines = append(lines, opsLocalized("ops.ingress.add", map[string]any{"cidrs": strings.Join(add, ", ")}))
		}
		if len(remove) > 0 {
			lines = append(lines, opsLocalized("ops.ingress.remove", map[string]any{"cidrs": strings.Join(remove, ", ")}))
		}
		if len(add) == 0 && len(remove) == 0 {
			lines = append(lines, opsLocalized("ops.ingress.current", nil))
		}
		lines = append(lines, opsLocalized("ops.ingress.sync_detail", nil))
		return json.Marshal(struct {
			OpsPreview
			HashFields []any `json:"hashFields"`
		}{
			OpsPreview: OpsPreview{Summary: opsLocalized("ops.ingress.sync", nil), Lines: lines},
			HashFields: fields,
		})
	}
	if tool == "sync_ingress_profile" {
		if err := checkAliyunEffect(ctx, fields); err != nil {
			return nil, err
		}
		if err := a.syncWebsiteHTTPS(ctx, cred, in.Region, ref[0], https, live.IPv4); err != nil {
			return nil, err
		}
		result["securityGroupMatches"] = true
	}
	return json.Marshal(result)
}

func aliWebsiteHTTPSDiff(old, want []string) (add, remove []string) {
	for _, cidr := range old {
		if !slices.Contains(want, cidr) {
			remove = append(remove, cidr)
		}
	}
	for _, cidr := range want {
		if !slices.Contains(old, cidr) {
			add = append(add, cidr)
		}
	}
	return add, remove
}

func (a aliyun) syncWebsiteHTTPS(ctx context.Context, cred *OpsCredential, region, group string, old, want []string) error {
	addCIDRs, removeCIDRs := aliWebsiteHTTPSDiff(old, want)
	var remove, add []aliWebsiteRule
	for _, cidr := range removeCIDRs {
		remove = append(remove, aliWebsiteRule{"443/443", cidr})
	}
	for _, cidr := range addCIDRs {
		add = append(add, aliWebsiteRule{"443/443", cidr})
	}
	if err := a.writeWebsiteRules(ctx, cred, region, group, "RevokeSecurityGroup", remove); err != nil {
		return err
	}
	if err := a.writeWebsiteRules(ctx, cred, region, group, "AuthorizeSecurityGroup", add); err != nil {
		return err
	}
	read, err := a.websiteGroupRules(ctx, cred, region, group)
	if err != nil {
		return err
	}
	var actual []string
	for _, rule := range read {
		if rule.Port == "443/443" {
			actual = append(actual, rule.CIDR)
		}
	}
	if !slices.Equal(actual, want) {
		return &UpstreamError{Status: http.StatusBadGateway}
	}
	return nil
}
