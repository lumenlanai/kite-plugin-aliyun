package aliyun

import "encoding/json"

type LocalText struct {
	ZH string `json:"zh"`
	EN string `json:"en"`
}

type Money struct {
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
}

type OpsPolicy struct {
	Read    string `json:"read"`
	Write   string `json:"write"`
	Cost    string `json:"cost"`
	Delete  string `json:"delete"`
	Unrated string `json:"unrated"`
}

type OpsBillItem struct {
	Label  string `json:"label"`
	Amount Money  `json:"amount"`
}

type OpsBilling struct {
	Status      string        `json:"status"`
	Balance     *Money        `json:"balance,omitempty"`
	MonthToDate *Money        `json:"monthToDate,omitempty"`
	Forecast    *Money        `json:"forecast,omitempty"`
	LastMonth   *Money        `json:"lastMonth,omitempty"`
	Items       []OpsBillItem `json:"items,omitempty"`
	FetchedAt   string        `json:"fetchedAt"`
}

type OpsKindCount struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Count  *int   `json:"count,omitempty"`
}

type OpsRegion struct {
	ID   string     `json:"id"`
	Name *LocalText `json:"name,omitempty"`
}

type OpsResources struct {
	Kinds     []OpsKindCount `json:"kinds,omitempty"`
	Access    string         `json:"access,omitempty"`
	Name      string         `json:"name,omitempty"`
	Policy    *OpsPolicy     `json:"policy,omitempty"`
	Status    string         `json:"status"`
	Code      string         `json:"code,omitempty"`
	Total     int            `json:"total"`
	Rows      []OpsResource  `json:"rows"`
	Next      string         `json:"next,omitempty"`
	FetchedAt string         `json:"fetchedAt"`
	Regions   []OpsRegion    `json:"regions,omitempty"` // only when the call asked about regions
}

type OpsTerminal struct {
	State    string `json:"state"`
	ServerID string `json:"serverId,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Address  string `json:"address"`
	Name     string `json:"name,omitempty"`
	Joinable bool   `json:"joinable"`
}

type OpsResource struct {
	Terminal        *OpsTerminal `json:"terminal,omitempty"`
	PublicAddresses []string     `json:"publicAddresses,omitempty"`
	ID              string       `json:"id"`
	Kind            string       `json:"kind"`
	Name            string       `json:"name"`
	State           string       `json:"state"`
	Region          string       `json:"region,omitempty"`
	Monthly         *Money       `json:"monthly,omitempty"`
	Detail          string       `json:"detail,omitempty"`
	DeviceID        string       `json:"deviceId,omitempty"`
	KiteManaged     bool         `json:"kiteManaged,omitempty"`
	Actions         []string     `json:"actions"`
	ReleaseAt       string       `json:"releaseAt,omitempty"`
	CallID          string       `json:"callId,omitempty"`
}

type OpsQuote struct {
	BandwidthPer    string `json:"bandwidthPer,omitempty"`
	Unit            Money  `json:"unit"`
	Per             string `json:"per"`
	Bandwidth       *Money `json:"bandwidth,omitempty"`
	MonthlyEstimate *Money `json:"monthlyEstimate,omitempty"`
	RevalidatedAt   string `json:"revalidatedAt,omitempty"`

	// Set for quotes of servers with a release time.
	MaxPerHour *Money      `json:"maxPerHour,omitempty"` // the instance alone, without its disk
	Traffic    *OpsTraffic `json:"traffic,omitempty"`
	VendorTime string      `json:"vendorTime,omitempty"`
}

type OpsTraffic struct {
	UnitPerGB     Money `json:"unitPerGB"`
	BandwidthMbps int   `json:"bandwidthMbps"`
}

type OpsPreviewItem struct {
	Kind    string     `json:"kind"`
	Name    string     `json:"name"`
	Detail  *LocalText `json:"detail,omitempty"`
	Note    *LocalText `json:"note,omitempty"`
	Cost    *Money     `json:"cost,omitempty"`
	CostPer string     `json:"costPer,omitempty"`

	// ID, ParentID and Auto let the host check what a release would delete.
	ID       string `json:"id,omitempty"`
	ParentID string `json:"parentId,omitempty"`
	Auto     bool   `json:"auto,omitempty"` // a snapshot Alibaba Cloud took by itself
}

type OpsPreview struct {
	Summary     LocalText        `json:"summary"`
	Lines       []LocalText      `json:"lines"`
	Quote       *OpsQuote        `json:"quote,omitempty"`
	Deletes     []OpsPreviewItem `json:"deletes,omitempty"`
	KeepsBilled []OpsPreviewItem `json:"keepsBilled,omitempty"`
	KeepsFree   []OpsPreviewItem `json:"keepsFree,omitempty"`
	Reason      string           `json:"reason,omitempty"`
	PreviewHash string           `json:"previewHash"`
}

type OpsServerOptions struct {
	Spot               *OpsSpotOptions   `json:"spot,omitempty"`
	SystemDiskCategory string            `json:"systemDiskCategory,omitempty"`
	PublicIP           string            `json:"publicIp,omitempty"`
	Ingress            string            `json:"ingress,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
	MetadataTokens     string            `json:"metadataTokens,omitempty"`
}

type OpsSpotOptions struct {
	Strategy      string      `json:"strategy"`
	PriceLimit    json.Number `json:"priceLimit,omitempty"`
	DurationHours *int        `json:"durationHours"`
	Interruption  string      `json:"interruption"`
}

type OpsCloudflareRanges struct {
	IPv4   []string `json:"ipv4"`
	ETag   string   `json:"etag"`
	SHA256 string   `json:"sha256"`
}

type OpsServerSpec struct {
	OpsServerOptions
	InstanceID    string               `json:"instanceId,omitempty"`
	EIPID         string               `json:"eipId,omitempty"`
	Region        string               `json:"region"`
	Zone          string               `json:"zone"`
	Image         string               `json:"image"`
	InstanceType  string               `json:"instanceType"`
	Name          string               `json:"name,omitempty"`
	DiskGiB       int                  `json:"diskGiB"`
	BandwidthMbps int                  `json:"bandwidthMbps"`
	SSHCIDRs      []string             `json:"sshCidrs,omitempty"`
	Cloudflare    *OpsCloudflareRanges `json:"cloudflare,omitempty"`
	// Set only when starting a server with an ESSD system disk.
	SystemDiskPerformanceLevel string `json:"systemDiskPerformanceLevel,omitempty"`
}

type OpsServerPrices struct {
	Currency         string      `json:"currency"`
	ComputePerHour   json.Number `json:"computePerHour"`
	DiskPerHour      json.Number `json:"diskPerHour"`
	OnDemandPerHour  json.Number `json:"onDemandPerHour"`
	EIPBoundPerHour  json.Number `json:"eipBoundPerHour,omitempty"`
	EIPIdlePerHour   json.Number `json:"eipIdlePerHour,omitempty"`
	EIPTrafficPerGB  json.Number `json:"eipTrafficPerGB,omitempty"`
	InterruptionRate *float64    `json:"interruptionRate,omitempty"`
	onDemandCompute  json.Number
	otherCharges     bool // billed on top of compute and the system disk
}

type OpsServerQuote struct {
	Spec         OpsServerSpec   `json:"spec"`
	Prices       OpsServerPrices `json:"prices"`
	PriceCeiling json.Number     `json:"priceCeiling,omitempty"`
}
