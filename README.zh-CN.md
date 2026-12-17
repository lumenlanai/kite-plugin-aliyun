# 云鸢阿里云插件

[English](README.md)

在云鸢里查看阿里云账户、账单、资源、网络和域名解析记录。支持预览和执行
ECS 与 VPC 操作，包括创建、启动、停止和释放实例，绑定弹性公网 IP，以及更新
网站入站配置。需要确认的操作由云鸢发起确认。

## 凭据和权限

使用专用 RAM 子账号的 AccessKey ID 和 AccessKey Secret。按使用的工具授予
所需权限。目录推荐的策略包括账单读取 `AliyunBSSReadOnlyAccess`、实例管理
`AliyunECSFullAccess` 和网络管理 `AliyunVPCFullAccess`。查看解析记录需授予
`alidns:DescribeDomainRecords` 权限。网站入站配置还会匿名读取 Cloudflare
公开的 IP 网段。

在云鸢中接入凭据。云鸢每次调用时通过 MCP 元数据把两个字段交给本机
stdio 进程。

## 构建与打包

使用 Go 1.26.12、Make、jq 和 zip。先执行 `make build` 再执行
`go test ./...`，供契约套件启动 stdio 程序。执行 `make package`
可生成 Linux、macOS 和 Windows 的 amd64 与 arm64 包。另有用于
读取包元数据的 `any` 包。

## 图标

1.0.0 使用云鸢的首字显示。离线构建期间无法核实厂商公开的品牌使用规范。
