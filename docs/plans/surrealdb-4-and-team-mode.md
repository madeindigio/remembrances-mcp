# Plan: SurrealDB 4 support and OSS team mode

- Created: 2026-11-27. Approved by the product owner on 2026-11-27.
- Suite epics: ALCH-EP-0010 (Stream A, SurrealDB 4) and ALCH-EP-0011 (Stream B, team mode).
- Timing: post-v1. v1 ships on 2026-12-15 on SurrealDB 3.x.
- Branches:
  - `feat/surrealdb-4` carries Stream A.
  - `feat/team-mode` carries Stream B, which does not depend on the engine.
  - `main` stays on 3.x until the ADR is accepted.
- Decision record: [ADR: SurrealDB 4 support](../adr/surrealdb-4-support.md).
- Each phase ships with its tests. Build and tests must pass before each commit.

## Stream A: SurrealDB 4

### A0. Dialect and tenancy probe

Extend `cmd/surrealql-probe` so it runs against a 3.3.x server and a 4.0.1 server, in
Docker, and covers:

- every statement the migrations emit;
- every tenancy clause in `internal/storage/tenancy.go`: the `where` and `whereAny`
  predicates, the parameters, `type::record` on org and scope, and legacy
  materialisation;
- the risky constructs: `type::record` on a name, BM25 with `search::score`, the shape
  of `INFO FOR DB` output, `RELATE`, `UPSERT`, and `RETURN` inside a transaction.

Cross-org and cross-scope isolation tests check that no row of org B is ever visible to
org A. They run on 3.x and on 4.x. A parse difference here blocks the whole stream.

### A1. Go SDK

Move from `surrealdb.go` v1.6.0 to `/v2` v2.0.1. Changes to handle:

- CBOR v2 sized kinds: decoding into `any` now yields int8 to uint32 and float32, so the
  type switches must cover them.
- A zero `time.Time` is now sent as NONE rather than NULL.
- `time.Duration` encoding.

### A2. SurrealQL fixes for 4

- Split the id-or-name entity lookups in `surrealdb_entities.go`. Never call
  `type::record` on a name.
- Add `ORDER BY` wherever order matters.
- Guard KNN queries against fields that have no HNSW index.

### A3. Migration v16 (planned as v15)

Idempotent. It does two things:

- runs `REBUILD INDEX` on the FULLTEXT indexes;
- records the engine major in `schema_version`.

Then re-tune the hybrid weights, with ranking regression fixtures.

### A4. Embedded wrapper

The wrapper lives in a separate repository, `/www/MCP/Remembrances/surrealdb-embedded`,
and its own agent does this work.

- Move the crate to 4.0.1 and drop `kv-rocksdb`.
- Open plain paths and `file://` with SurrealKV.
- Register `surreal_version` with purego.
- Add the experimental-upgrade datastore option.

The Remembrances side changes only the URL mapping, version detection and the
prebuilt library.

### A5. `migrate-v4`

Modelled on migrate-v3. It works in this order:

1. Detect the old store, from the open error, RocksDB file heuristics or the engine
   major in `schema_version`.
2. Make a mandatory backup copy. Verify it by checksum, and refuse to start without
   enough free disk.
3. Export with a `surreal` 3.x binary.
4. Import into a new SurrealKV 4 store.
5. Verify the row count of every table, plus search parity.
6. Leave the original untouched.

Options and related changes:

- `--in-place-experimental` opts in to the upstream one-way upgrade, after the backup.
- `--dry-run` checks and reports without writing.
- External databases get a runbook, and the same command with ws:// endpoints.
- At startup, a 4.x refusal error points at `migrate-v4`.

### A6. Docs

- README upgrade section.
- `docs/SURREALDB_EMBEDDED.md`.
- CHANGELOG breaking-change entry.
- CI matrix: embedded 4, remote 4, and a check that remote 3.3 is refused (amended 2026-11-28: remote 3.x is no longer supported).

## Stream B: OSS team mode

The goal is one shared memory for everyone who holds a valid team token. There are no
roles, ACLs or per-user filtering; fine-grained permissions belong to the commercial
AlchemAI Mem module.

### B1. Migration v15 (planned as v16)

Idempotent. It creates these tables:

| Table | Fields |
|---|---|
| `team` | name, org |
| `team_token` | team, label, secret_hash, created_at, last_used_at, revoked_at, invite |
| `team_invite` | team, code_hash, max_uses, uses, expires_at, revoked_at, created_by |

### B2. Token and invite core

- Tokens have the form `rmt_<id>_<secret>`, with a 256-bit secret. Only SHA-256 of the
  secret is stored, and checks use a constant-time comparison.
- Invite codes are hashed the same way.
- Redeeming a code is one transaction that checks `uses < max_uses`, not expired and
  not revoked. That rules out a double spend.
- Tokens and invites can be revoked and can expire.
- Logs, `created_by` and the audit trail carry the token id, never the secret.

### B3. Auth provider

Same pattern as Mem: an `HTTPAuthProvider` whose middleware installs a fixed
`principal.Principal`:

- Org: the team org;
- Scopes: the team scope only;
- WriteScope: the team scope;
- User: the member's token id, used for attribution only.

Rule 1 of `PrincipalMiddleware` keeps that principal. The provider covers both MCP
Streamable HTTP and the REST API.

### B4. Startup guards

- Team mode together with any other auth provider, such as Mem, refuses to start.
- Team mode requires the mcp-http or http transport.
- Binding a non-loopback address without auth is a startup error unless
  `--insecure-no-auth` is set. This is a breaking change: the Docker images default to
  team mode.
- With team mode on and no team created yet, MCP and REST traffic is refused. Only the
  health endpoint answers.

### B5. Admin socket and CLI

- Commands: `team init`, `team token issue|list|revoke`, `team invite create|list|revoke`.
- The CLI talks to the running server over a unix socket at `<data-dir>/admin.sock`.
  - The socket is created under umask 0077, so it is never briefly world-accessible.
  - The peer uid must equal the server's uid, or be root. A test checks that a second
    uid is refused.
- When no server is running, the CLI opens the datastore directly.
- A secret is printed once, to the command's stdout, or written to a 0600 file named by
  `--token-file` or `REMEMBRANCES_TEAM_TOKEN_FILE`. It never goes to the server log.
- Windows: the CLI works offline only. A named pipe is a follow-up.

### B6. Invites over MCP and REST

- Members create invites through an MCP tool and a REST endpoint. A config switch,
  `team-invites: members|admin-cli`, defaults to `members`.
- `POST /team/redeem` is unauthenticated and rate limited. It returns the token once.

### B7. Docs and deployment

- README "Team mode" section and `docs/TEAM_MODE.md`.
- `docker/README.md` covers bootstrap through `docker exec`.
- A docker compose example with Caddy terminating TLS.
- CHANGELOG breaking-change entry.

## Ordering

- Migration numbers: planned as Stream A v15 and Stream B v16, with whichever branch
  landed second renumbering. Outcome (2026-11-28): team mode landed first and took v15;
  the SurrealDB 4 engine migration is v16.
- A0, A1 and B1 to B3 run in parallel.
