# Team mode

Team mode makes one Remembrances server the shared memory of a team. Everyone
who holds a valid team token reads and writes the same memory: the facts,
vectors, knowledge base, graph, events and code index one member stores, every
other member finds.

There are no roles, ACLs or per-user filtering. Fine-grained permissions
(private and group scopes, grants, SSO) are what the commercial AlchemAI Mem
module adds; team mode is deliberately the simplest useful multi-user setup.

## Enabling it

```yaml
# config.yaml
team-mode: true          # GOMEM_TEAM_MODE=true
mcp-http: true
mcp-http-addr: ":3000"   # MCP clients connect here (/mcp)
http: true
http-addr: ":8080"       # HTTP API: /health, /team/invites, /team/redeem
```

Team mode needs at least one network transport (`--mcp-http` or `--http`) and
refuses to start next to any other auth provider (for example AlchemAI Mem):
two identity sources would disagree about who a caller is.

Until a team exists, MCP and the HTTP API answer `503 Service Unavailable` with
a message that points at `remembrances-mcp team init`. Only `GET /health`
answers `200`, on both listeners, so orchestrators see a live process.

## Bootstrap

```bash
remembrances-mcp team init --name "Acme"
```

This creates the team and prints its first token, labelled `admin`, to stdout,
once. Everything else the command says goes to stderr, so the token can be
captured:

```bash
TOKEN=$(remembrances-mcp team init --name "Acme")
```

For unattended setups, write it to a file instead. The file is created with
mode 0600 and an existing file is never overwritten:

```bash
remembrances-mcp team init --name "Acme" --token-file /run/secrets/rm-admin-token
# or: REMEMBRANCES_TEAM_TOKEN_FILE=/run/secrets/rm-admin-token remembrances-mcp team init
```

MCP clients send the token as a bearer token:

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

### Adopting an existing single-user memory

A datastore that was used before team mode holds its rows in the legacy
single-user org, which team members cannot see. `--adopt-legacy` copies the
local user's legacy memory (its personal scope and the unassigned scope, what
stdio mode reads) into the team scope:

```bash
remembrances-mcp team init --name "Acme" --adopt-legacy
```

An HTTP deployment that told users apart by `user_id` also holds one personal
scope per label. Those are private to each label and are left out by default,
because every team member can read whatever is adopted; the CLI says how many
rows it left out. Add `--adopt-legacy-all-users` to copy them as well.

It prints how many rows of each table it will copy, then copies them. It
copies and never moves: the originals stay, so stdio mode keeps seeing them.
The copies get deterministic ids, so running it again copies only rows that
appeared since. Facts, vectors, knowledge base documents, events and entities
are adopted. Graph relationships and code indexes are not, because their links
and project-wide keys would need remapping: re-index projects in team mode. By
default `team init` does not touch legacy data.

## The team CLI

```text
remembrances-mcp team init [--name NAME] [--token-file FILE] [--adopt-legacy [--adopt-legacy-all-users]]
remembrances-mcp team token issue [--label LABEL] [--expires 30d|RFC3339] [--token-file FILE]
remembrances-mcp team token list [--json]
remembrances-mcp team token revoke ID
remembrances-mcp team invite create [--max-uses N] [--expires 7d|RFC3339|never] [--token-file FILE]
remembrances-mcp team invite list [--json]
remembrances-mcp team invite revoke ID
```

The CLI finds the server the same way the server finds its datastore: from
`--config`, the standard config location, `GOMEM_*` variables and flags
(`--db-path`, `--surrealdb-url`, ...).

It first talks to the running server over a unix socket, `admin.sock`, next to
the embedded datastore (for `db-path: surrealkv:///data/remembrances.db`,
that is `/data/admin.sock`; override with `admin-socket`). When nothing
answers, it opens the datastore itself; an embedded datastore admits one
process at a time, so this offline path is for when the server is stopped.
`--offline` skips the socket.

The socket is created under umask 0077 and is mode 0600. A connection whose
peer uid is neither the server's nor root is closed unanswered (SO_PEERCRED on
Linux, LOCAL_PEERCRED on macOS). Run the CLI as the server's user, which in the
Docker images is what `docker exec` does. On Windows there is no admin socket;
the CLI works offline only, with the server stopped.

## Tokens

A token looks like `rmt_<id>_<secret>`. The id is public: it is what
`token list`, the logs and `created_by` show. The secret is 256 random bits;
the server stores only its SHA-256 digest and compares in constant time, so a
token cannot be recovered from the datastore, only revoked and reissued.

Every member token runs as the same principal: the team org, the team scope as
the only read scope and the write scope. Each token has its own `app_user`
record, used for attribution only (`created_by` on rows), never for filtering.

`last_used_at` is updated at most once a minute per token.

## Invites

An invite code (`rmi_<id>_<secret>`) lets a newcomer obtain a token without
the operator handing one out. It has a use count (`--max-uses`, default 1) and
an expiry (default 7 days).

Members create invites with their own token:

- MCP tools `team_create_invite`, `team_list_invites`, `team_revoke_invite`,
  registered only in team mode;
- `POST /team/invites` on the HTTP API, body `{"max_uses": 1, "expires_at":
  "2026-12-31T00:00:00Z"}`, both optional.

A member invite expires after 7 days by default and at most 30 days ahead,
and allows at most 1000 uses. Operator invites from the CLI are not capped.

The operator creates them with `team invite create`. Setting
`team-invites: admin-cli` (`GOMEM_TEAM_INVITES`) turns the member surface off:
the tools and `POST /team/invites` answer 403, and only the CLI can create,
list or revoke invites.

The newcomer redeems the code:

```bash
curl -X POST https://memory.example.com/team/redeem \
  -d '{"code": "rmi_...", "label": "bob laptop"}'
# {"token": "rmt_...", "token_id": "..."}
```

`POST /team/redeem` is the only route of team mode without authentication. It
returns the token once, with `Cache-Control: no-store`. Every refused code gets
the same `400 {"error": "invalid or unusable invite code"}`, whether the code
does not exist, expired, was revoked or is used up. Redemption is one database
transaction that checks and spends a use together, so concurrent redemptions
of the last use yield exactly one token.

It is rate limited per client IP (per /64 for IPv6) with a token bucket, `team-redeem-rate`
attempts per minute (default 5; `GOMEM_TEAM_REDEEM_RATE`), answering 429 with
`Retry-After`.

The client IP is the connection's peer address. `X-Forwarded-For` is a header
any client can send, so by default it is ignored, and behind a reverse proxy
every client then shares the proxy's bucket. To give each client its own
bucket, list the proxy's addresses in `trusted-proxies`
(`GOMEM_TRUSTED_PROXIES=172.30.42.10/32,fd00:42::10/128`, CIDRs or single
addresses). Name the proxy's own addresses, not its whole network: a Docker
network also holds its gateway, which every client arriving through
docker-proxy appears as, and trusting it would put them all in one bucket. The header is then read only when the direct peer is inside one
of those networks, and only from right to left: each proxy appends the
address it received the request from, so the first address that is not itself
a trusted proxy is the client, and whatever the client wrote further left is
never read. List only proxies you run, and make sure they overwrite or append
to the header rather than pass a client's value through unchecked (Caddy's
`reverse_proxy` does by default).

## Threat model

What a team token can do: everything any MCP tool or HTTP route can do, on the
whole team memory. Read every row, write, update and delete any row, index
code, create and revoke invites (unless `team-invites: admin-cli`). Treat a
team token like a password to the shared memory. There is no "read-only" or
"own rows only" token; that is AlchemAI Mem.

What a team token cannot do: reach rows outside the team scope (the legacy
single-user org, or another org), manage tokens (issue, list, revoke tokens is
CLI only), or touch the admin socket.

Revocation: `team token revoke ID` takes effect on the next request; there is
no token cache. It also revokes every invite that token created, the tokens
redeemed from those invites, and in turn their invites, so a member about to
leave cannot mint an invite and come back with a fresh token. People invited
by a revoked member therefore lose access with it; issue them new tokens.
Revoking an invite on its own stops further redemptions; tokens already
redeemed from it stay valid and are revoked one by one. A lost token is
revoked, not rotated.

Secrets never appear in the server log: logs carry token and invite ids only.
The CLI prints a secret only to its own stdout or a 0600 file.

Transport security is not team mode's job. Terminate TLS in front of the
server (see `docker/compose.team.yml`); a bearer token over plain HTTP on a
network is readable by anyone on the path.

An unauthenticated server is no longer allowed on a non-loopback address:
binding `:3000`, `0.0.0.0:8080` or a public address with no auth provider is a
startup error unless `--insecure-no-auth` is set. Team mode is the simplest
way to satisfy it.

## stdio and require-principal

When `--http` is the only network transport, the stdio MCP transport also
runs, as it always has, and stdio calls run as the local single-user principal
in the legacy org, not as the team. That is deliberate: stdio is reachable only
by whoever started the process, and it is the single-user memory of the local
agent. It does not see the team memory and team members do not see it.

Team mode does not turn on `--require-principal`. Every networked request in
team mode already carries a principal, because the team auth provider fails
closed and installs one; what `--require-principal` would add is refusing the
stdio local principal and the legacy fallback, which would break the stdio
path described above. Turn it on separately if no local stdio use is wanted.

In team mode the MCP server instructions do not list indexed code projects:
they are built once at startup, possibly before the team exists, and would
show the local user's projects. Members run `code_list_projects`.

The core's own background work (the knowledge-base watcher, code indexing
started at boot) runs as a service principal of the team once a team exists,
so what it indexes is visible to the members.

## Knowledge-base documents

Knowledge-base documents (schema v17) are team documents like every other row:

- Tags, aliases, status and the other metadata are shared, not personal. A tag
  one member adds, every member sees and filters on.
- Any member can tag, edit, mark outdated, supersede or delete any document of
  the team scope; there is no owner check. The audit fields record who did it:
  `created_by`, `updated_by` (last write) and, on a status change,
  `outdated_by`, `outdated_at` and `outdated_reason`. `kb_get_document`
  returns them.
- Wiki links, backlinks, `kb_related_documents` and the wanted-document list
  are resolved with the same scoped query as search, so a link never resolves
  to, and never reveals, a document outside the caller's scopes. A link whose
  only match is in another scope is reported as unresolved (wanted). A
  backlink is a link that resolves to the document, not one whose slug merely
  matches its file name.
- Writes are scoped like the rest of the memory: `kb_add_document` writes in
  the caller's write scope (the team scope for members), and
  `kb_update_document_metadata`, `kb_mark_outdated` and `kb_delete_document`
  act on the scope of the document they picked (the one `kb_get_document`
  returns).
- Files under the server's `--knowledge-base` directory are indexed by the
  watcher as the team's service principal, so they belong to the team scope.
  The tools touch those files only for callers in the service principal's org
  and write scope, which every member is: `kb_add_document` writes the file
  (with its `tags` argument in the front matter; `virtual: true` stores a
  document without a file), the metadata tools rewrite only the front matter
  keys they change, and `kb_delete_document` removes the file. stdio calls
  run in the legacy single-user org (see above): they do not see these
  documents, and the tools never touch the KB files for them (their documents
  are virtual, deletes keep the files, metadata updates are database-only).

Per-document permissions are not part of team mode; AlchemAI Mem can add them
on the same tenancy columns.

## Configuration keys

| Key | Env | Default | Meaning |
|---|---|---|---|
| `team-mode` | `GOMEM_TEAM_MODE` | `false` | Enable team mode |
| `insecure-no-auth` | `GOMEM_INSECURE_NO_AUTH` | `false` | Allow serving without auth on a non-loopback address |
| `admin-socket` | `GOMEM_ADMIN_SOCKET` | `<data dir>/admin.sock` | Admin socket path |
| `team-invites` | `GOMEM_TEAM_INVITES` | `members` | `members` or `admin-cli` |
| `team-redeem-rate` | `GOMEM_TEAM_REDEEM_RATE` | `5` | Redemptions per client IP per minute |
| `trusted-proxies` | `GOMEM_TRUSTED_PROXIES` | empty | CIDRs whose `X-Forwarded-For` is believed (comma separated in the env) |

## Limitations

- One team per datastore.
- No per-member permissions (AlchemAI Mem).
- Windows: no admin socket, CLI offline only; a named pipe is a follow-up.
- `--adopt-legacy` does not adopt graph relationships or code indexes.
