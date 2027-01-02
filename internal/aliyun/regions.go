package aliyun

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"
)

// regionReadTimeout ends a one-region read or a region list before the host's limit does, which
// would stop the plugin process.
const regionReadTimeout = 12 * time.Second

// regionNames holds the short names of the regions known at this release.
var regionNames = map[string]LocalText{
	"cn-qingdao":     {ZH: "青岛", EN: "Qingdao"},
	"cn-beijing":     {ZH: "北京", EN: "Beijing"},
	"cn-zhangjiakou": {ZH: "张家口", EN: "Zhangjiakou"},
	"cn-huhehaote":   {ZH: "呼和浩特", EN: "Hohhot"},
	"cn-wulanchabu":  {ZH: "乌兰察布", EN: "Ulanqab"},
	"cn-hangzhou":    {ZH: "杭州", EN: "Hangzhou"},
	"cn-shanghai":    {ZH: "上海", EN: "Shanghai"},
	"cn-wuhan-lr":    {ZH: "武汉", EN: "Wuhan"},
	"cn-shenzhen":    {ZH: "深圳", EN: "Shenzhen"},
	"cn-heyuan":      {ZH: "河源", EN: "Heyuan"},
	"cn-guangzhou":   {ZH: "广州", EN: "Guangzhou"},
	"cn-chengdu":     {ZH: "成都", EN: "Chengdu"},
	"cn-zhongwei":    {ZH: "中卫", EN: "Zhongwei"},
	"cn-hongkong":    {ZH: "中国香港", EN: "Hong Kong (China)"},
	"ap-southeast-1": {ZH: "新加坡", EN: "Singapore"},
	"ap-southeast-3": {ZH: "吉隆坡", EN: "Kuala Lumpur"},
	"ap-southeast-5": {ZH: "雅加达", EN: "Jakarta"},
	"ap-southeast-6": {ZH: "马尼拉", EN: "Manila"},
	"ap-southeast-7": {ZH: "曼谷", EN: "Bangkok"},
	"ap-southeast-8": {ZH: "柔佛", EN: "Johor"},
	"ap-northeast-1": {ZH: "东京", EN: "Tokyo"},
	"ap-northeast-2": {ZH: "首尔", EN: "Seoul"},
	"us-west-1":      {ZH: "硅谷", EN: "Silicon Valley"},
	"us-east-1":      {ZH: "弗吉尼亚", EN: "Virginia"},
	"eu-central-1":   {ZH: "法兰克福", EN: "Frankfurt"},
	"eu-west-1":      {ZH: "伦敦", EN: "London"},
	"eu-west-2":      {ZH: "巴黎", EN: "Paris"},
	"eu-west-3":      {ZH: "阿姆斯特丹", EN: "Amsterdam"},
	"me-east-1":      {ZH: "迪拜", EN: "Dubai"},
	"me-central-1":   {ZH: "利雅得", EN: "Riyadh"},
	"na-south-1":     {ZH: "墨西哥", EN: "Mexico"},
	"sa-east-1":      {ZH: "圣保罗", EN: "São Paulo"},
}

// opsRegion names a region from the table, else with what Alibaba Cloud calls
// it, else not at all.
func opsRegion(id, vendorName string) OpsRegion {
	region := OpsRegion{ID: id}
	name, known := regionNames[id]
	if !known {
		name = LocalText{ZH: vendorName, EN: vendorName}
	}
	if name.ZH != "" {
		region.Name = &name
	}
	return region
}

// regionList answers list_resources for the kind "region": every region the
// account can read, the default one first.
func (a aliyun) regionList(ctx context.Context, cred *OpsCredential, region string, view OpsResources) (json.RawMessage, error) {
	var response struct {
		Regions struct {
			Region []struct{ RegionId, LocalName string }
		}
	}
	if err := a.rpc(ctx, cred, "ecs", region, "DescribeRegions", nil, &response); err != nil {
		return nil, err
	}
	for _, found := range response.Regions.Region {
		// An ID no call would accept is left out.
		if !validRegion(found.RegionId) {
			continue
		}
		view.Regions = append(view.Regions, opsRegion(found.RegionId, found.LocalName))
	}
	// A reply without a usable list is not an account without regions.
	if len(view.Regions) == 0 {
		return nil, errUncertainOutcome
	}
	slices.SortStableFunc(view.Regions, func(x, y OpsRegion) int {
		rank := func(r OpsRegion) int {
			if r.ID == "cn-hangzhou" {
				return 0
			}
			return 1
		}
		return cmp.Compare(rank(x), rank(y))
	})
	return json.Marshal(view)
}
