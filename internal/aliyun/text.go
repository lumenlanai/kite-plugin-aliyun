package aliyun

import (
	"fmt"
	"strings"
)

// The vendor preview strings are from the core's 30db0f6 agenttext catalog.
var messages = map[string]LocalText{
	"mcp.result.hidden":               {ZH: "[已隐藏]", EN: "[hidden]"},
	"ops.eip.attach":                  {ZH: "绑定固定公网 IP", EN: "Attach fixed public IP"},
	"ops.eip.replaced":                {ZH: "目标服务器当前的公网 IP {ip} 会解绑并保留，解绑后仍可能收保有费。", EN: "The destination server’s current public IP {ip} will be detached and kept. Retention charges may apply."},
	"ops.ingress.sync":                {ZH: "更新网站来源地址", EN: "Update website source addresses"},
	"ops.ingress.sync_detail":         {ZH: "按 Cloudflare 公布的地址更新 HTTPS 规则。现有 SSH 规则保留。", EN: "Update HTTPS rules from Cloudflare’s published ranges. Existing SSH rules are retained."},
	"ops.ingress.target":              {ZH: "目标服务器：{server}（{region}）", EN: "Target server: {server} ({region})"},
	"ops.ingress.add":                 {ZH: "将新增放开的 443 网段：{cidrs}", EN: "HTTPS 443 ranges to allow: {cidrs}"},
	"ops.ingress.remove":              {ZH: "将撤销的 443 网段：{cidrs}", EN: "HTTPS 443 ranges to remove: {cidrs}"},
	"ops.ingress.current":             {ZH: "当前 443 规则与 Cloudflare 公布的网段一致，无增删变更。", EN: "Current HTTPS 443 rules already match Cloudflare’s published ranges; no changes."},
	"ops.preview.create_server":       {ZH: "创建服务器", EN: "Create server"},
	"ops.preview.ensure_network":      {ZH: "准备网络（放开 SSH 22 端口）", EN: "Prepare network (open SSH port 22)"},
	"ops.preview.ensure_network_hint": {ZH: "缺少默认交换机或可复用安全组时，可能新建专有网络、交换机与安全组，并添加 SSH 22 端口入站放行规则。", EN: "If no default vSwitch or reusable security group exists, this may create a VPC, vSwitch and security group, and add inbound SSH port 22 rules."},
	"ops.preview.release_server":      {ZH: "释放服务器", EN: "Release server"},
	"ops.preview.start_server":        {ZH: "启动服务器", EN: "Start server"},
	"ops.preview.stop_server":         {ZH: "停止服务器", EN: "Stop server"},
	"ops.preview.stop_billing":        {ZH: "按阿里云停机计费规则：按量付费实例停机后，若未开启节省停机模式，或云盘、固定公网 IP 等资源仍保留，系统盘与数据盘等仍会持续计费；具体费用以阿里云页面为准。", EN: "Alibaba Cloud billing rules: after a pay-as-you-go server stops, its system disk, data disks and other retained resources such as a fixed public IP keep being billed unless economical stop mode is enabled. Check Alibaba Cloud for the actual charges."},
	"ops.preview.ssh_sources":         {ZH: "允许 SSH 登录的来源：{sources}", EN: "SSH allowed from: {sources}"},
	"ops.price.compute":               {ZH: "计算 {price}/时", EN: "Compute {price}/hr"},
	"ops.price.disk":                  {ZH: "系统盘 {price}/时", EN: "System disk {price}/hr"},
	"ops.price.eip_bound":             {ZH: "公网 IP 绑定时保有费 {price}/时", EN: "Public IP retention while attached {price}/hr"},
	"ops.price.eip_idle":              {ZH: "公网 IP 未绑定时保有费 {price}/时", EN: "Public IP retention while detached {price}/hr"},
	"ops.price.eip_stopped":           {ZH: "停机期间公网 IP 保有费按未绑定价估算上限。", EN: "The detached public IP rate is used as the upper estimate while the server is stopped."},
	"ops.price.on_demand":             {ZH: "按量对照价 {price}/时", EN: "On-demand comparison {price}/hr"},
	"ops.price.rebuild":               {ZH: "重建后须重新设置管理员密码并接入电脑。旧机的对话、日志和密钥不会迁入，旧盘可保留到另行确认释放。", EN: "A replacement needs a new administrator password and device enrollment. Local conversations, logs and keys do not migrate. The old disk can be retained until release is approved."},
	"ops.price.running_disk":          {ZH: "已经在收的盘费 {price}/时", EN: "System disk already billed {price}/hr"},
	"ops.price.spot_ceiling":          {ZH: "本次确认的抢占计算价格上限 {price}/时", EN: "Spot compute ceiling for this approval {price}/hr"},
	"ops.price.spot_rate":             {ZH: "所选可用区历史回收率 {rate}", EN: "Historical interruption rate in this zone {rate}"},
	"ops.price.spot_stop":             {ZH: "抢占式实例可能被回收。节省停机会保留数据，停机期间仍收盘费。公网 IP 保有费见上方。", EN: "Spot capacity may be interrupted. Economical stop retains data and disk charges continue. Public IP retention charges are listed above."},
	"ops.price.spot_terminate":        {ZH: "抢占式实例可能被回收。释放式回收会删除设置为随实例删除的云盘。", EN: "Spot capacity may be interrupted. Reclamation deletes disks configured to be deleted with the instance."},
	"ops.price.start_compute":         {ZH: "开机后新增运行费 {price}/时", EN: "Additional compute when running {price}/hr"},
	"ops.price.traffic":               {ZH: "公网流量 {price}/GB", EN: "Public traffic {price}/GB"},
	"ops.price.website_https":         {ZH: "开放 HTTPS（443）端口，仅限 Cloudflare 回源地址（共 {count} 个网段）。", EN: "Open HTTPS (443) to Cloudflare origin-pull addresses only ({count} ranges)."},
	"ops.price.website_no_ssh":        {ZH: "不开放 SSH（22）端口。", EN: "SSH (22) is not opened."},
	"ops.release.eip_kept":            {ZH: "公网 IP 未绑定期间按 ¥0.03/时收保有费。", EN: "An unattached public IP incurs a ¥0.03 hourly retention charge."},
}

func text(locale, key string, values map[string]any) string {
	entry := messages[key]
	value := entry.ZH
	if locale == "en" && entry.EN != "" {
		value = entry.EN
	}
	if value == "" {
		return key
	}
	for name, replacement := range values {
		value = strings.ReplaceAll(value, "{"+name+"}", fmt.Sprint(replacement))
	}
	return value
}
