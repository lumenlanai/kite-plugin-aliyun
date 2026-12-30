package aliyun

import (
	"fmt"
	"strings"
)

// The vendor preview strings are from the core's 30db0f6 agenttext catalog.
var messages = map[string]LocalText{
	"mcp.result.hidden":          {ZH: "[已隐藏]", EN: "[hidden]"},
	"ops.eip.attach":             {ZH: "绑定固定公网 IP", EN: "Attach fixed public IP"},
	"ops.eip.replaced":           {ZH: "目标服务器当前的公网 IP {ip} 会解绑并保留，解绑后仍可能收保有费。", EN: "The destination server’s current public IP {ip} will be detached and kept. Retention charges may apply."},
	"ops.ingress.sync":           {ZH: "更新网站来源地址", EN: "Update website source addresses"},
	"ops.ingress.sync_detail":    {ZH: "按 Cloudflare 公布的地址更新 HTTPS 规则。现有 SSH 规则保留。", EN: "Update HTTPS rules from Cloudflare’s published ranges. Existing SSH rules are retained."},
	"ops.preview.create_server":  {ZH: "创建服务器", EN: "Create server"},
	"ops.preview.release_server": {ZH: "释放服务器", EN: "Release server"},
	"ops.preview.start_server":   {ZH: "启动服务器", EN: "Start server"},
	"ops.preview.ssh_sources":    {ZH: "允许 SSH 登录的来源：{sources}", EN: "SSH allowed from: {sources}"},
	"ops.price.compute":          {ZH: "计算 {price}/时", EN: "Compute {price}/hr"},
	"ops.price.disk":             {ZH: "系统盘 {price}/时", EN: "System disk {price}/hr"},
	"ops.price.eip_bound":        {ZH: "公网 IP 绑定时保有费 {price}/时", EN: "Public IP retention while attached {price}/hr"},
	"ops.price.eip_idle":         {ZH: "公网 IP 未绑定时保有费 {price}/时", EN: "Public IP retention while detached {price}/hr"},
	"ops.price.eip_stopped":      {ZH: "停机期间公网 IP 保有费按未绑定价估算上限。", EN: "The detached public IP rate is used as the upper estimate while the server is stopped."},
	"ops.price.on_demand":        {ZH: "按量对照价 {price}/时", EN: "On-demand comparison {price}/hr"},
	"ops.price.rebuild":          {ZH: "重建后须重新设置管理员密码并接入电脑。旧机的对话、日志和密钥不会迁入，旧盘可保留到另行确认释放。", EN: "A replacement needs a new administrator password and device enrollment. Local conversations, logs and keys do not migrate. The old disk can be retained until release is approved."},
	"ops.price.running_disk":     {ZH: "已经在收的盘费 {price}/时", EN: "System disk already billed {price}/hr"},
	"ops.price.spot_ceiling":     {ZH: "本次确认的抢占计算价格上限 {price}/时", EN: "Spot compute ceiling for this approval {price}/hr"},
	"ops.price.spot_rate":        {ZH: "所选可用区历史回收率 {rate}", EN: "Historical interruption rate in this zone {rate}"},
	"ops.price.spot_stop":        {ZH: "抢占式实例可能被回收。节省停机会保留数据，停机期间仍收盘费。公网 IP 保有费见上方。", EN: "Spot capacity may be interrupted. Economical stop retains data and disk charges continue. Public IP retention charges are listed above."},
	"ops.price.spot_terminate":   {ZH: "抢占式实例可能被回收。释放式回收会删除设置为随实例删除的云盘。", EN: "Spot capacity may be interrupted. Reclamation deletes disks configured to be deleted with the instance."},
	"ops.price.start_compute":    {ZH: "开机后新增运行费 {price}/时", EN: "Additional compute when running {price}/hr"},
	"ops.price.traffic":          {ZH: "公网流量 {price}/GB", EN: "Public traffic {price}/GB"},
	"ops.release.eip_kept":       {ZH: "公网 IP 未绑定期间按 ¥0.03/时收保有费。", EN: "An unattached public IP incurs a ¥0.03 hourly retention charge."},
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
