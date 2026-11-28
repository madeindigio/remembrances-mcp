---
title: "Team Mode: a shared online memory"
linkTitle: "Team Mode"
weight: 4
description: >
  Run one Remembrances server as the shared memory of a team, with team tokens, invites and TLS
---

Team mode makes one Remembrances server the shared memory of a team. Everyone
who holds a valid **team token** reads and writes the same memory: the facts,
vectors, knowledge base, graph, events and code index one member stores, every
other member finds.

There are no roles, ACLs or per-user permissions. Team mode is deliberately
the simplest useful multi-user setup; see
[Team mode vs AlchemAI Mem](#team-mode-vs-alchemai-mem).

## Concepts

| Term | What it is |
|---|---|
| Team | One per datastore. Created once with `remembrances-mcp team init`. |
| Team token | `rmt_<id>_<secret>`. Sent by MCP clients as `Authorization: Bearer rmt_...`. Full read/write access to the team memory. |
| Invite code | `rmi_<id>_<secret>`. Traded for a new token at `POST /team/redeem`. Has a use count and an expiry. |
| Admin socket | `admin.sock` in the datastore's directory. The team CLI talks to the running server through it. |
| Operator | Whoever runs the server process and its CLI. Only the operator issues, lists and revokes tokens. |

The id part of a token or invite is public (it shows in `token list`, in the
logs and in `created_by`). The secret is 256 random bits; the server stores
only its SHA-256 digest, so a lost token cannot be recovered, only revoked and
reissued.

Every token runs as the same principal (the team org and the team scope).
Each token has its own user record, used only to attribute rows
(`created_by`), never to filter them.

## Deploying a shared online memory

Team mode needs at least one network transport, MCP Streamable HTTP
(`--mcp-http`) and/or the HTTP API (`--http`):

```yaml
# config.yaml
team-mode: true          # GOMEM_TEAM_MODE=true
mcp-http: true
mcp-http-addr: ":3000"   # MCP clients connect here (/mcp)
http: true
http-addr: ":8080"       # HTTP API: /health, /team/invites, /team/redeem
```

Until a team exists, MCP and the HTTP API answer `503 Service Unavailable`
with a message that points at `remembrances-mcp team init`. Only `GET /health`
answers `200`, on both listeners, so orchestrators see a live process.

Team mode refuses to start next to another auth provider (for example the
AlchemAI Mem module): two identity sources would disagree about who a caller
is.

**Always put TLS in front.** A bearer token over plain HTTP on a network is
readable by anyone on the path. Team mode does not terminate TLS itself.

### Docker with Caddy (recommended)

The Docker images default to team mode, with MCP on port 3000 and the HTTP API
on 8080. The repository ships `docker/compose.team.yml`, which puts Caddy in
front with automatic HTTPS. Neither Remembrances port is published; only Caddy
reaches them.

```bash
TEAM_DOMAIN=memory.example.com docker compose -f docker/compose.team.yml up -d
docker compose -f docker/compose.team.yml exec remembrances \
  remembrances-mcp team init --name "Acme"
```

The relevant part of the compose file:

```yaml
services:
  remembrances:
    image: ghcr.io/madeindigio/remembrances-mcp:cpu
    expose: ["3000", "8080"]
    environment:
      # Trust only Caddy's own address, not the subnet (see Trusted proxies).
      GOMEM_TRUSTED_PROXIES: "172.30.42.10/32"
    networks: [team]
    volumes:
      - remembrances-data:/data
      - remembrances-kb:/knowledge-base
  caddy:
    image: caddy:2
    ports: ["80:80", "443:443", "443:443/udp"]
    environment:
      TEAM_DOMAIN: ${TEAM_DOMAIN:?set TEAM_DOMAIN to the public host name}
    networks:
      team:
        ipv4_address: 172.30.42.10
    volumes:
      - ./Caddyfile.team:/etc/caddy/Caddyfile:ro
networks:
  team:
    ipam:
      config:
        - subnet: 172.30.42.0/24
```

And `docker/Caddyfile.team`, which sends `/team/*` and `/health` to the HTTP
API and everything else (`/mcp`) to the MCP listener:

```caddyfile
{$TEAM_DOMAIN} {
	encode zstd gzip

	handle /team/* {
		reverse_proxy remembrances:8080
	}
	handle /health {
		reverse_proxy remembrances:8080
	}
	handle {
		# MCP Streamable HTTP streams server-sent events: do not buffer.
		reverse_proxy remembrances:3000 {
			flush_interval -1
		}
	}
}
```

With a single container instead of compose, bind the ports to loopback and
put your own TLS proxy in front:

```bash
docker run -d --name remembrances-mcp \
  -p 127.0.0.1:3000:3000 -p 127.0.0.1:8080:8080 \
  -v /path/to/data:/data -v /path/to/kb:/knowledge-base \
  ghcr.io/madeindigio/remembrances-mcp:cpu
docker exec remembrances-mcp remembrances-mcp team init --name "Acme"
```

`docker exec` runs as the container's user, which is what the admin socket
(`/data/admin.sock`) requires.

To run a Docker image **without** authentication instead, which is only safe
on a private machine, set `GOMEM_TEAM_MODE=false` and
`GOMEM_INSECURE_NO_AUTH=true`.

### Bare binary

```bash
remembrances-mcp --team-mode \
  --mcp-http --mcp-http-addr :3000 \
  --http --http-addr :8080 \
  --db-path surrealkv:///srv/remembrances/remembrances.db
```

Then, as the same OS user, in another shell:

```bash
remembrances-mcp team init --name "Acme" --db-path surrealkv:///srv/remembrances/remembrances.db
```

Put a TLS reverse proxy (Caddy, nginx, a load balancer) in front, routing
`/mcp` to port 3000 and `/team/*` and `/health` to port 8080, as in the
Caddyfile above. If the proxy runs on the same host, you can bind
`127.0.0.1:3000` and `127.0.0.1:8080` so that nothing else reaches the ports.

## Bootstrap: `team init`

```bash
remembrances-mcp team init --name "Acme"
```

This creates the team and prints its first token, labelled `admin`, to
**stdout, once**. Everything else goes to stderr, so the token can be captured:

```bash
TOKEN=$(remembrances-mcp team init --name "Acme")
```

For unattended setups, write it to a file. The file is created with mode 0600
and an existing file is never overwritten:

```bash
remembrances-mcp team init --name "Acme" --token-file /run/secrets/rm-admin-token
# or
REMEMBRANCES_TEAM_TOKEN_FILE=/run/secrets/rm-admin-token remembrances-mcp team init --name "Acme"
```

## Tokens

Issue one token per person or machine, so that you can revoke them one by one:

```bash
remembrances-mcp team token issue --label "alice laptop"
remembrances-mcp team token issue --label "ci runner" --expires 30d
remembrances-mcp team token issue --label "bob" --expires 2026-12-31T00:00:00Z --token-file ./bob.token
remembrances-mcp team token list            # add --json for scripts
remembrances-mcp team token revoke <id>
```

`--expires` takes a duration (`72h`, `30d`) or an RFC 3339 time; the default
is never. `last_used_at` is updated at most once a minute per token.

**Revocation** takes effect on the next request (there is no token cache). It
also revokes every invite that token created, the tokens redeemed from those
invites, and in turn their invites, so a member about to leave cannot mint an
invite and come back with a fresh token. People invited by a revoked member
lose access with it; issue them new tokens. A lost token is revoked, not
rotated.

Managing tokens (issue, list, revoke) is CLI only; a team token cannot do it.

## Invites

An invite code lets a newcomer get a token without the operator handing one
out. It has a use count (default 1) and an expiry (default 7 days).

### Operator invites (CLI)

```bash
remembrances-mcp team invite create --max-uses 5 --expires 14d
remembrances-mcp team invite create --expires never
remembrances-mcp team invite list
remembrances-mcp team invite revoke <id>
```

Operator invites from the CLI are not capped.

### Member invites (MCP tools and HTTP)

Any member can create invites with their own token, unless the operator set
`team-invites: admin-cli`. Member invites expire after 7 days by default,
at most 30 days ahead, and allow at most 1000 uses.

MCP tools, registered only in team mode:

| Tool | Arguments |
|---|---|
| `team_create_invite` | `max_uses` (default 1), `expires_in_hours` (default 168) |
| `team_list_invites` | none; shows id, uses, creator, expiry, status (never the codes) |
| `team_revoke_invite` | `id` |

HTTP API, `POST /team/invites` (both fields optional):

```bash
curl -X POST https://memory.example.com/team/invites \
  -H "Authorization: Bearer rmt_..." \
  -d '{"max_uses": 1, "expires_at": "2026-12-31T00:00:00Z"}'
```

With `team-invites: admin-cli` (`GOMEM_TEAM_INVITES=admin-cli`) the tools and
`POST /team/invites` answer 403, and only the CLI can create, list or revoke
invites.

Revoking an invite stops further redemptions; tokens already redeemed from it
stay valid and are revoked one by one.

### Redeeming an invite

The newcomer trades the code for a token:

```bash
curl -X POST https://memory.example.com/team/redeem \
  -d '{"code": "rmi_...", "label": "bob laptop"}'
# {"token": "rmt_...", "token_id": "..."}
```

- `POST /team/redeem` is the only team mode route without authentication.
- The token is returned once, with `Cache-Control: no-store`.
- Every refused code gets the same `400 {"error": "invalid or unusable invite code"}`,
  whether it does not exist, expired, was revoked or is used up.
- Redemption is one database transaction, so concurrent redemptions of the
  last use yield exactly one token.
- It is rate limited per client IP (per /64 for IPv6): `team-redeem-rate`
  attempts per minute (default 5), answering `429` with `Retry-After`.

## Connecting MCP clients

Members configure their MCP client with the server's `/mcp` URL and their
token as a bearer token.

Generic MCP JSON (Claude Code `.mcp.json`, and clients with the same format):

```json
{
  "mcpServers": {
    "remembrances": {
      "type": "http",
      "url": "https://memory.example.com/mcp",
      "headers": { "Authorization": "Bearer rmt_..." }
    }
  }
}
```

Claude Code from the command line:

```bash
claude mcp add --transport http remembrances https://memory.example.com/mcp \
  --header "Authorization: Bearer rmt_..."
```

Keep the token out of shared, committed config files; it is a password to the
whole team memory.

## The admin socket and the team CLI

The CLI finds the server the same way the server finds its datastore: from
`--config`, the standard config location, `GOMEM_*` variables and the
connection flags (`--db-path`, `--surrealdb-url`, ...).

1. It first talks to the running server over `admin.sock` in the datastore's
   directory. For `db-path: surrealkv:///data/remembrances.db` that is
   `/data/admin.sock`. Override it with `admin-socket` (`GOMEM_ADMIN_SOCKET`).
2. When nothing answers, it opens the datastore itself. An embedded datastore
   admits one process at a time, so this offline path is for when the server
   is stopped. `--offline` skips the socket.

The socket is mode 0600 (created under umask 0077). A connection whose peer
uid is neither the server's nor root is closed unanswered. Run the CLI as the
server's user (`docker exec` does that in the images).

On **Windows** there is no admin socket: the CLI works offline only, with the
server stopped.

Full CLI reference:

```text
remembrances-mcp team init [--name NAME] [--token-file FILE] [--adopt-legacy [--adopt-legacy-all-users]]
remembrances-mcp team token issue [--label LABEL] [--expires 30d|RFC3339] [--token-file FILE]
remembrances-mcp team token list [--json]
remembrances-mcp team token revoke ID
remembrances-mcp team invite create [--max-uses N] [--expires 7d|RFC3339|never] [--token-file FILE]
remembrances-mcp team invite list [--json]
remembrances-mcp team invite revoke ID

connection flags (every command):
  --config FILE  --db-path PATH  --admin-socket PATH  --surrealdb-url URL
  --surrealdb-user U  --surrealdb-pass P  --surrealdb-namespace NS  --surrealdb-database DB
  --embedding-dimension N  --offline
```

## Trusted proxies and TLS

The redeem rate limit uses the connection's peer address. `X-Forwarded-For` is
a header any client can send, so by default it is ignored, and behind a
reverse proxy every client then shares the proxy's bucket.

To give each client its own bucket, list the proxy's **own** addresses in
`trusted-proxies` (CIDRs or single addresses):

```bash
GOMEM_TRUSTED_PROXIES=172.30.42.10/32,fd00:42::10/128
```

```yaml
trusted-proxies: ["172.30.42.10/32"]
```

- Name only the proxy's addresses, **never a whole Docker network**: the
  network also holds its gateway, which every client arriving through
  docker-proxy appears as, and trusting it would put them all in one bucket.
  The compose file trusts Caddy's `/32` for that reason.
- The header is read only when the direct peer is a trusted proxy, and only
  right to left: the first address that is not itself a trusted proxy is the
  client.
- List only proxies you run, and make sure they overwrite or append to the
  header instead of passing a client's value through. Caddy's `reverse_proxy`
  does this by default; do not add `trusted_proxies` to the Caddyfile unless
  another proxy of yours sits in front of Caddy.

## Adopting an existing memory

A datastore used before team mode keeps its rows in the legacy single-user
org, which team members cannot see. `--adopt-legacy` copies the local user's
legacy memory (its personal scope and the unassigned scope, what stdio mode
reads) into the team scope:

```bash
remembrances-mcp team init --name "Acme" --adopt-legacy
```

An HTTP deployment that told users apart by `user_id` also holds one personal
scope per label. Those are left out by default, because every team member can
read whatever is adopted; the CLI says how many rows it left out. To copy them
as well:

```bash
remembrances-mcp team init --name "Acme" --adopt-legacy --adopt-legacy-all-users
```

- It prints how many rows of each table it will copy, then copies them.
- It **copies, never moves**: the originals stay, so stdio mode keeps seeing them.
- Copies get deterministic ids, so running it again copies only new rows.
- Facts, vectors, knowledge base documents, events and entities are adopted.
  Graph relationships and code indexes are not: re-index projects in team mode.
- Without `--adopt-legacy`, `team init` does not touch legacy data.

## stdio and `require-principal`

When `--http` is the only network transport, the stdio MCP transport also
runs, and stdio calls run as the local single-user principal in the legacy
org, not as the team. stdio is reachable only by whoever started the process;
it does not see the team memory and team members do not see it.

Team mode does not turn on `--require-principal`. Every networked request
already carries a principal; `--require-principal` would additionally refuse
the stdio local principal. Turn it on separately if no local stdio use is
wanted.

Code tools called by team members (any token caller is a tenant) only work on
directories inside `code-tools-roots`; with no roots configured they are
disabled for members. In team mode the MCP server instructions do not list
indexed code projects; members run `code_list_projects`.

## Unauthenticated servers are refused

Independently of team mode, serving without any authentication on a
non-loopback address is now a **startup error**. Binding `:3000`, `3000`,
`0.0.0.0:8080` or a public address with no auth provider fails with:

```text
refusing to serve without authentication on a non-loopback address: --mcp-http-addr ":3000" listens on every interface or a public one;
enable --team-mode, bind a loopback address (for example 127.0.0.1:3000), or pass --insecure-no-auth to accept the risk
```

Fixes, from best to worst: enable `--team-mode`, bind `127.0.0.1`, or pass
`--insecure-no-auth` (`GOMEM_INSECURE_NO_AUTH=true`) on a private machine only.
stdio mode is unaffected.

## Threat model and limits

**A team token can** do everything any MCP tool or HTTP route can do, on the
whole team memory: read every row, write, update and delete any row, index
code, and create and revoke invites (unless `team-invites: admin-cli`). Treat
it like a password to the shared memory. There is no read-only or
"own rows only" token.

**A team token cannot** reach rows outside the team scope (the legacy
single-user org, or another org), manage tokens, or touch the admin socket.

**Secrets** never appear in the server log: logs carry token and invite ids
only. The CLI prints a secret only to its own stdout or a 0600 file.

**Transport security** is your proxy's job: terminate TLS in front of the
server.

Limits:

- One team per datastore.
- No per-member permissions.
- Windows: no admin socket; the CLI works offline only.
- `--adopt-legacy` does not adopt graph relationships or code indexes.

## Team mode vs AlchemAI Mem

Team mode is the open-source, all-or-nothing option: **everyone with a token
sees and changes everything**. If you need any of the following, that is the
commercial **AlchemAI Mem** module, not team mode:

- roles, ACLs or per-user permissions;
- private and group scopes, grants, read-only or "own rows only" access;
- SSO / an external identity provider.

The two cannot run together: team mode refuses to start when another auth
provider such as AlchemAI Mem is loaded.

## Configuration keys

| Key | Env | Default | Meaning |
|---|---|---|---|
| `team-mode` | `GOMEM_TEAM_MODE` | `false` | Enable team mode (needs `mcp-http` or `http`) |
| `insecure-no-auth` | `GOMEM_INSECURE_NO_AUTH` | `false` | Allow serving without auth on a non-loopback address |
| `admin-socket` | `GOMEM_ADMIN_SOCKET` | `admin.sock` next to the datastore | Admin socket path |
| `team-invites` | `GOMEM_TEAM_INVITES` | `members` | Who may create invites: `members` or `admin-cli` |
| `team-redeem-rate` | `GOMEM_TEAM_REDEEM_RATE` | `5` | Redemptions per client IP per minute |
| `trusted-proxies` | `GOMEM_TRUSTED_PROXIES` | empty | Proxy addresses/CIDRs whose `X-Forwarded-For` is believed (comma separated in the env) |

Team mode tables are created by schema migration v15. See also
[Configuration](../configuration/) and [SurrealDB 4](../surrealdb/).
