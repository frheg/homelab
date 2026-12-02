# SearXNG through Proton VPN (gluetun proxy)

Status: draft, waiting for approval. Nothing is applied.

## Problem

SearXNG returns almost no results. duckduckgo and startpage serve CAPTCHAs, brave
returns HTTP 429. All outgoing engine requests leave from the home IP with the default
SearXNG user agent, so the engines treat the traffic as a bot.

Findings behind this (checked 2026-11-27):

- Pod `searxng` is 1/1 Ready, healthz 200, DNS works now.
- `/stats/errors`: duckduckgo CAPTCHA, startpage CAPTCHA (suspended 3600s), brave
  too many requests (suspended 180s), all at 100%.
- Test queries returned 0 results.
- The startup log shows engines the image no longer ships (aol, aol images, aol videos,
  svgrepo, torch) and radio browser and wikidata failing init on startup DNS.

## Goal

SearXNG's outgoing engine requests leave through a Proton VPN exit IP instead of the
home IP. If the VPN is down they fail closed and never go out directly.

## Design

    athena / hackathon --> searxng (ns searxng) --> gluetun (ns vpn-egress) --> Proton WireGuard --> engines
                           HTTP proxy :8888 only

- New namespace `vpn-egress`, labeled `profile.kratos/homelab: "true"` so profctl starts
  and stops it with the profile. It holds gluetun, which needs `NET_ADMIN` and
  `/dev/net/tun`. Keeping it out of the `searxng` namespace leaves searxng restricted.
- Gluetun Deployment:
  - one replica, `strategy: Recreate`, no `replicas` field (same convention as searxng)
  - image pinned by digest
  - env: `VPN_SERVICE_PROVIDER=protonvpn`, `VPN_TYPE=wireguard`, `HTTPPROXY=on`,
    `HTTPPROXY_LISTENING_ADDRESS=:8888`, `SERVER_COUNTRIES=<chosen>`
  - `WIREGUARD_PRIVATE_KEY` from a sops secret
  - control server only on 127.0.0.1, used for probes
- Service `gluetun.vpn-egress:8888`, ClusterIP.
- NetworkPolicies:
  - gluetun ingress: only namespaces labeled `vpn.kratos/access=true`, port 8888
  - searxng egress: DNS, gluetun:8888 and nothing else (fail closed)
  - searxng ingress policies unchanged
- `platform/searxng/settings.yml`:
  - `outgoing.proxies: { all://: [http://gluetun.vpn-egress:8888] }`
  - `outgoing.extra_proxy_timeout: 10`, `request_timeout: 6`
  - enable `bing`, `mojeek`, `qwant`; tune `suspended_times` for VPN IPs
  - remove aol, aol images, aol videos, svgrepo, torch
- Flux: new `platform/vpn-egress/` (namespace, deployment, service, netpol, sops secret),
  added to `platform/kustomization.yaml`.

## Owner tasks

1. Proton account, Downloads, WireGuard configuration, generate a config for a standard
   server. Take only the `PrivateKey`.
2. Hand the key over through the sops workflow (it is not read or printed).
3. Choose the exit country.

## Rollout order

1. Add gluetun namespace, Deployment and sops secret.
2. From inside gluetun confirm the public IP differs from the home IP and is a Proton IP.
3. Add the searxng proxy setting and engine changes.
4. Add the searxng egress policy last, after the proxy path is confirmed.
5. Run three queries against `/search?format=json`; check `unresponsive_engines` and
   result count.

## Risks and rollback

- Proton exit IPs are shared and can be flagged too. Mitigation: change
  `SERVER_COUNTRIES` or restart gluetun for a new IP. Duckduckgo and startpage may still
  CAPTCHA; brave should improve.
- If gluetun is down, search stops completely (by design). Check how `mcp-web` in
  athena handles searxng errors before step 3.
- Cold start of gluetun takes a few seconds; fine under the cold-start tolerance rule.
- Rollback: remove `outgoing.proxies` and the searxng egress policy.

## Open decisions

- Exit country.
- Liveness probe only, or also an alert when the tunnel is down.
- Whether to follow up with egress policies and Pod Security labels for other namespaces
  (separate plan).

## Later, optional

- Valkey cache for repeated queries (keeps searxng otherwise stateless).
