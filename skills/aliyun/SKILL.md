---
name: aliyun
description: Operate Alibaba Cloud from Kite - account, billing, servers, networks and DNS. Read this before creating, starting, stopping or releasing anything.
---

# Alibaba Cloud in Kite

Tools appear with the `aliyun_` prefix, for example `aliyun_list_resources`. The short names below leave it out; call each tool by the full name shown in your current tool list. Use only the tools you can see: a Kite setup may keep some of them for its own screens. If a tool named here is missing, say so and let the user do that step in Kite or in the Alibaba Cloud console.

## Read first

- `get_account` checks that the connection works and returns the account currency.
- `get_billing` returns the balance, this month's and last month's bills, and a forecast.
- `list_resources` lists one kind in one region: `server` (default), `disk`, `snapshot`, `ip`, `security_group` or `vpc`. **Always pass `region`**; without it you only see `cn-hangzhou`. When the reply has `next`, pass it back as `cursor`. An empty page in one region does not mean the account is empty: `kind: "region"` returns the regions you can list.
- `list_network` lists the VPCs, subnets and security groups of a region.
- `list_dns_records` lists the Alibaba Cloud DNS records of a `domain`.
- `check_ingress_profile` compares a website server's HTTPS source addresses with Cloudflare's published ranges.

To act on a server (`start_server`, `associate_eip`, `check_ingress_profile`, `sync_ingress_profile` and their previews), pass the `region` from that server's row in `list_resources`: without it only a few regions are searched, and the server may be reported as not found.

## Confirmations

Reading runs directly. Creating, starting and releasing a server, `ensure_network`, `associate_eip` and `sync_ingress_profile` are held for the user's decision: the reply says `needs_confirmation` and carries a `callId` and a preview. Tell the user what the preview says, then wait. Check the result with `kite_get_ops_call` and that `callId`. Do not send the same call again while it is waiting, and never report it as done before the result says so.

`stop_server` may run at once, without a confirmation. Ask the user before calling it. Its preview names the target server and explains what keeps being billed after the server stops.

The user's settings for this connection can require more confirmations or turn actions off. Do not try another route around a refusal.

## Start a stopped server

1. `list_resources` with the `region`, to get the server's ID and state.
2. `preview_start_server` with `instanceId` and `region`, and tell the user the price. If it returns `server_billing_unknown`, follow that row under [When something fails](#when-something-fails).
3. `start_server` with the same arguments, and wait for the confirmation.
4. `list_resources` again and report the state you read.

## Create a server

1. Agree on region, instance type, system disk size (`diskGiB`), image, public IP and release time.
2. `quote_server` with those arguments. `region`, `instanceType` and `diskGiB` are required; `create_server` also needs `image`, so choose it now. Show the hourly price and, when given, the monthly estimate. Traffic and other charges may come on top.
3. `create_server` with the same arguments as the quote. The preview in the confirmation is the price the user approves. If anything changes, quote again.
4. Read the receipt, then `list_resources`, and report the server ID, address and release time you actually got.

`create_server` prepares its own network; do not call `ensure_network` for it.

`ensure_network` prepares a network for another server and opens SSH port 22 to the `sshCidrs` you pass. Its preview shows the region, optional zone, instance type, the normalized SSH sources, and warns that a VPC, vSwitch and security group may be created. If the approved sources change, it returns `ops_preview_stale`.

- With the default `ingress: "ssh-relay"`, pass a non-empty `sshCidrs`: the IPv4 or IPv6 CIDR ranges allowed to reach SSH on port 22. A `/0` prefix, an IPv4-mapped IPv6 range, or a combination that together covers all IPv4 or IPv6 addresses is refused. Pass the same list to `quote_server` and `create_server`.
- With `ingress: "cloudflare-https"`, the new server accepts HTTPS on port 443 from Cloudflare only, and `sshCidrs` is not required. If you pass it, SSH is also allowed from those ranges. Quote and create with the same list, or leave `sshCidrs` out of `create_server` to use the quoted list; a different list returns `ops_preview_stale`.
- If you are not sure which source ranges to allow, ask the user first. Never make one up or pass `/0`, IPv4-mapped IPv6 ranges, or split ranges that cover the whole address space.

`publicIp` can be `ephemeral` (default), `eip` or `none`. `spot` makes a preemptible server that Alibaba Cloud can reclaim; agree on that with the user first.

## Release time

A release time makes Alibaba Cloud release the server by itself.

- Set it when you create the server, with `autoReleaseAt` in UTC, exactly as `2030-01-02T15:04:00Z`. Alibaba Cloud requires it to be at least 30 minutes ahead and within three years, and drops the seconds. Work it out from the current time and tell the user the local time too.
- The image must bring a system disk only.
- **Check it**: the receipt and the server's row in `list_resources` carry `releaseAt`. If it is missing, say that no release time is confirmed.
- No tool here changes or removes a release time afterwards; the user does that in the Alibaba Cloud console.
- Automatic release covers the server. An elastic IP (`publicIp: "eip"`) stays and is still billed, and so can kept disks and snapshots. Check `list_resources` for `ip`, `disk` and `snapshot` after the release time.

## Stop or release

**Stopping keeps the server.** It can still cost money: disks and elastic IPs go on being billed, and unless the server is stopped in economical mode, so do compute resources. `stop_server` does not choose the mode, so do not say that a stopped server is free. Its preview shows the target server and what goes on being billed. See [Economical mode](https://www.alibabacloud.com/help/en/ecs/user-guide/economical-mode).

**Releasing removes the server and cannot be undone.**

1. `preview_release_server` with `region` and `instanceId`. `deleteDisks` decides about the system disk, `releaseEip` about an attached elastic IP.
2. Tell the user what is deleted, what is kept and still billed, and what is kept free. Ask before choosing `deleteDisks` or `releaseEip`.
3. `release_server` with the same arguments, and wait for the confirmation. A running server is released without being stopped first.
4. `list_resources` for `server`, `disk`, `ip` and `snapshot` to see what is left.

## Fixed public IP and website addresses

- `associate_eip` attaches an existing elastic IP (`eipId`, `instanceId`). The server's current public IP can be detached and kept, which can still be billed.
- `sync_ingress_profile` updates the HTTPS rules of a website server from Cloudflare's ranges. Run `check_ingress_profile` first.

## When something fails

| Code | What to do |
| --- | --- |
| `server_sold_out` | Offer another instance type, zone or region. |
| `server_insufficient_balance` | The user tops up the account. |
| `server_quota_exceeded` | The user raises the quota or frees resources. |
| `credential_rejected` | The user updates the AccessKey in Kite. Never ask for the key in the chat. |
| `ops_permission_denied` | The RAM user lacks a permission; point to the connection guide. |
| `ops_preview_stale` | Something changed. Preview again and ask again. |
| `server_release_blocked` | Deletion protection or a subscription server. Do not work around it. |
| `server_billing_unknown` | No reliable price. Do not create with a release time on a guess. When starting a server: tell the user it was not started, because Kite can't work out what it will cost once it's running; common reasons are fixed-bandwidth billing or extra charges such as a paid image. They can start it from the ECS instance list in the Alibaba Cloud console and check the cost there. Do not retry or try another route. |
| `mcp_input_invalid` | Check the arguments against the tool's schema. With a release time, an image with data disks is refused. Invalid, whole-space or IPv4-mapped `sshCidrs` are refused. |
| `ops_outcome_unknown` | The action may or may not have happened. See below. |

**After an unknown or partial result, never just retry**: a second create can give a second server. Read with `list_resources` first, in the right region (`callId` narrows servers to one create). A failed create that says `notCreated` left no server. Otherwise report every ID you find, including disks, IPs and security groups, and let the user decide what to release.
