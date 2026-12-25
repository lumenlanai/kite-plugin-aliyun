# 云鸢阿里云插件

[English](README.md)

在云鸢里查看阿里云账户、账单、资源、网络和域名解析记录。支持预览和执行
ECS 与 VPC 操作，包括创建、启动、停止和释放实例，绑定弹性公网 IP，以及更新
网站入站配置。需要确认的操作由云鸢发起确认。新建服务器时可以带上释放时间，到时由阿里云
自动释放。

## 连接阿里云账号

在云鸢里安装插件，填专用 RAM 子账号的 AccessKey ID 和 AccessKey Secret，
不要用主账号的。页面上的「查看教程」里有一段在阿里云 Cloud Shell 里运行的
脚本，也有手动步骤。下面这些系统策略一次加全：

| 系统策略 | 用途 |
| --- | --- |
| `AliyunECSFullAccess` | 实例、磁盘、安全组和报价 |
| `AliyunVPCFullAccess` | 专有网络 |
| `AliyunEIPFullAccess` | 弹性公网 IP |
| `AliyunBSSReadOnlyAccess` | 余额、账单和价格 |
| `AliyunDNSReadOnlyAccess` | 解析记录 |

阿里云的请求要用密钥签名，所以云鸢每次调用时把密钥交给插件。网站入站配置
还会匿名读取 Cloudflare 公开的 IP 网段。

## 构建与打包

使用 Go 1.26.12、Make、jq 和 zip。先执行 `make build` 再执行
`go test ./...`，供契约套件启动 stdio 程序。执行 `make package`
可生成 Linux、macOS 和 Windows 的 amd64 与 arm64 包。另有用于
读取包元数据的 `any` 包。

## 图标

1.0.0 使用云鸢的首字显示。离线构建期间无法核实厂商公开的品牌使用规范。
