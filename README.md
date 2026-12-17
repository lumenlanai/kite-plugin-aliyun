# Kite plugin for Alibaba Cloud

[简体中文](README.zh-CN.md)

Alibaba Cloud operations for Kite. View the account, billing, resources,
networks and DNS records. Preview and execute supported ECS and VPC operations,
including creating, starting, stopping and releasing instances, attaching an
elastic IP, and updating the website ingress profile. Kite handles approvals
for these operations.

## Credentials

Use a dedicated RAM account with an AccessKey ID and AccessKey Secret.
Grant only the permissions needed for the tools you will use. The catalog
lists `AliyunBSSReadOnlyAccess` for billing, `AliyunECSFullAccess` for
ECS and `AliyunVPCFullAccess` for networking. DNS reads require permission
for `alidns:DescribeDomainRecords`. If you use the website ingress profile,
the plugin also reads Cloudflare's public IP ranges anonymously.

Bind the credentials in Kite. The host supplies the two fields to the stdio
process for each call through MCP metadata.

## Build and package

Use Go 1.26.12, Make, jq and zip. Run `make build` before `go test ./...`
so the contract suite can start the stdio executable. Run `make package`
to build Linux, macOS and Windows ZIPs for amd64 and arm64. The `any`
ZIP contains the package metadata without the executable.

## Icon

Version 1.0.0 uses Kite's default initial. The vendor's public brand
guidelines could not be verified during the offline build.
