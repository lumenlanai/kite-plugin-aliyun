# Kite plugin for Alibaba Cloud

[简体中文](README.zh-CN.md)

Alibaba Cloud operations for Kite. View the account, billing, resources,
networks and DNS records. Preview and execute supported ECS and VPC operations,
including creating, starting, stopping and releasing instances, attaching an
elastic IP, and updating the website ingress profile. Kite handles approvals
for these operations. A new server can carry a release time, after which
Alibaba Cloud releases it on its own.

## Connect an Alibaba Cloud account

In Kite, install the plugin and enter the AccessKey ID and AccessKey Secret of a
dedicated RAM user, not of your main account. "View the guide" on that page has
a script for Alibaba Cloud Shell and the same steps by hand. Grant all of these
system policies at once:

| Policy | Used for |
| --- | --- |
| `AliyunECSFullAccess` | Instances, disks, security groups and quotes |
| `AliyunVPCFullAccess` | Networks |
| `AliyunEIPFullAccess` | Elastic IP addresses |
| `AliyunBSSReadOnlyAccess` | Balance, bills and prices |
| `AliyunDNSReadOnlyAccess` | DNS records |

Alibaba Cloud requests are signed with the key, so Kite hands it to the plugin
for each call. If you use the website ingress profile, the plugin also reads
Cloudflare's public IP ranges anonymously.

## Build and package

Use Go 1.26.12, Make, jq and zip. Run `make build` before `go test ./...`
so the contract suite can start the stdio executable. Run `make package`
to build Linux, macOS and Windows ZIPs for amd64 and arm64. The `any`
ZIP contains the package metadata without the executable.

## Icon

Version 1.0.0 uses Kite's default initial. The vendor's public brand
guidelines could not be verified during the offline build.
