---
title: "SurrealDB 4.x and upgrading from 3.x"
linkTitle: "SurrealDB 4"
weight: 3
description: >
  Supported SurrealDB versions, embedded and external setups, and how to move a 3.x datastore to SurrealDB 4
---

Remembrances stores everything (facts, vectors, knowledge base, graph, events,
code index) in SurrealDB. From this release it runs on **SurrealDB 4.x only**,
both embedded and against an external server. This page explains what is
supported, how to configure each mode, and how to move an existing 3.x
datastore (everything written by v2.5.x and earlier).

## Support matrix

| Mode | Configured with | Supported SurrealDB | Storage engine |
|---|---|---|---|
| Embedded (in-process) | `db-path` | 4.0.1 (bundled) | SurrealKV |
| External server | `surrealdb-url` | 4.x | whatever the server uses |

Not supported any more:

- **Embedded 3.x stores**: a RocksDB store (what a plain `db-path` created up
  to v2.5.x) or a SurrealKV store written by 3.x. The server refuses them at
  startup, without touching the files, and points at `remembrances-mcp migrate-v4`.
- **External servers older than 4.0**, 3.3.x included. The server refuses to
  connect and points at `migrate-v4` or the export/import runbook below.
- SurrealDB 2.x datastores, which were already on their way out in the 3.x line.

## Embedded mode

The embedded engine is SurrealDB 4.0.1 and it stores data in SurrealKV.
SurrealDB 4 removed RocksDB, so a plain path, `surrealkv://` and `file://`
all open SurrealKV (`rocksdb://` is still accepted and also opens SurrealKV).

```yaml
# config.yaml
db-path: "~/.remembrances/remembrances4.db"      # plain path: SurrealKV
# db-path: "surrealkv:///data/remembrances.db"   # explicit, same engine
surrealdb-namespace: "test"
surrealdb-database: "test"
```

```bash
remembrances-mcp --db-path ~/.remembrances/remembrances4.db
# or
GOMEM_DB_PATH=surrealkv:///data/remembrances.db remembrances-mcp
```

An embedded datastore admits one process at a time. Commands that open it
directly (`team ... --offline`, `migrate-v4`, `repair-v13`) need the server
stopped.

### Why 3.x stores are refused

SurrealKV in SurrealDB 4.0.1 migrates a store **in place** as soon as it is
opened: RocksDB files are moved to `_rocksdb_backup/`, and a 3.x SurrealKV
store is rewritten so that 3.x can no longer open it. To keep that from
happening behind your back, Remembrances classifies the path *before* opening
it and refuses either kind of 3.x store. The files stay byte-identical.

You can run the same detection yourself:

```bash
remembrances-mcp check-store ~/.remembrances/remembrances.db
echo $?   # 0: SurrealDB 4 can open it, 3: a 3.x store, 4: unrecognised directory
```

## External server mode

Point Remembrances at a SurrealDB 4.x server:

```yaml
# config.yaml
surrealdb-url: "ws://localhost:8000"
surrealdb-user: "root"
surrealdb-pass: "root"
surrealdb-namespace: "test"
surrealdb-database: "test"
```

```bash
# A local 4.x server for testing
surreal start --user root --pass root surrealkv:///var/lib/surreal/data

remembrances-mcp --surrealdb-url ws://localhost:8000 \
  --surrealdb-user root --surrealdb-pass root
```

When `surrealdb-url` is set, the remote server is used; otherwise `db-path`
selects the embedded engine. `surrealdb-start-cmd` can still start a server
when the first connection fails.

## Upgrading from v2.5.x and earlier

### Before you start

1. **Run any pending v13 repair with v2.5.1 first.** If v2.5.x reports
   `N hidden rows found from an older version` at startup, or `/health`
   answers `degraded: v13-repair-needed`, run the repair with the v2.5.1
   binary before upgrading:

   ```bash
   remembrances-mcp repair-v13 --dry-run   # v2.5.1, server stopped
   remembrances-mcp repair-v13
   ```

2. **Stop Remembrances.** Nothing may hold the datastore during the move.
3. **Have free disk.** For an embedded store, `migrate-v4` needs about
   3.3 times the size of the store at its peak (see `migrate-v4 --help`).
4. **Get two `surreal` binaries**: a 3.x one (3.2 or newer) to export and a
   4.x one to import. The Docker images already carry both (3.3.5 and 4.0.1).

### Embedded datastore: `migrate-v4`

`migrate-v4` never opens or modifies the source. It:

1. backs the source up to `<source>.backup-<UTC timestamp>` and checks the
   sha256 of every file;
2. exports a working copy of the backup with the 3.x binary;
3. imports the dump into a **new** SurrealKV 4 store at `--target` (which must
   not exist) with the 4.x binary;
4. compares the row count of every table, plus one vector (KNN) search and
   one full-text search on both sides, and writes a JSON report next to the
   target (`<target>.migrate-v4-report.json`).

Step by step:

```bash
# 1. Check the preconditions and print the plan. Nothing is written.
remembrances-mcp migrate-v4 \
  --source ~/.remembrances/remembrances.db \
  --target ~/.remembrances/remembrances4.db \
  --surreal3-binary /opt/surreal-3.3.5/surreal \
  --surreal4-binary /opt/surreal-4.0.1/surreal \
  --dry-run

# 2. Run it.
remembrances-mcp migrate-v4 \
  --source ~/.remembrances/remembrances.db \
  --target ~/.remembrances/remembrances4.db \
  --surreal3-binary /opt/surreal-3.3.5/surreal \
  --surreal4-binary /opt/surreal-4.0.1/surreal

# 3. Point db-path at the target and start the server.
remembrances-mcp --db-path ~/.remembrances/remembrances4.db
```

Keep the original store and the backup until you are satisfied with the new
one. Useful flags: `--work-dir` (dumps and working copy, default next to the
target), `--report` (report path).

A local store that already defines root users (for example one that ran under
`surreal start --user ... --pass ...`) refuses the temporary credentials.
Pass one of its root users with `--source-user` and the password location
with `--source-pass` (see [Passwords](#passwords)). `migrate-v4` never falls
back to unauthenticated access.

#### In Docker

The images never open a 3.x volume: at startup they print the exact command
for their own paths. For the CPU and CUDA images:

```bash
docker run --rm -v <your /data volume>:/data \
  --entrypoint /app/remembrances-mcp <image> migrate-v4 \
  --source /data/remembrances.db --target /data/remembrances4.db \
  --surreal3-binary /usr/local/bin/surreal3 --surreal4-binary /usr/local/bin/surreal4
# then run the image with -e GOMEM_DB_PATH=surrealkv:///data/remembrances4.db
```

For the all-in-one image (with `surreal` and Ollama inside), whose 3.x store
was created with root user `root`:

```bash
docker run --rm -v <your /data volume>:/data -e REMEMBRANCES_MIGRATE_SOURCE_PASS=root \
  --entrypoint /usr/local/bin/remembrances-mcp <image> migrate-v4 \
  --source /data/database.db --target /data/database4.db \
  --surreal3-binary /usr/local/bin/surreal3 --surreal4-binary /usr/local/bin/surreal --source-user root
# then run the image with -e REMEMBRANCES_SURREAL_STORE=/data/database4.db
```

Add `--dry-run` to see the plan first.

#### In-place upgrade (not recommended)

`--in-place-experimental` lets a 4.x binary upgrade the store itself, RocksDB
and 3.x SurrealKV alike, after the verified backup. It is SurrealDB's
experimental, **one-way** upgrade: the backup is your only rollback. Prefer
the default export/import.

### External 3.x server

Remembrances will not connect to a 3.x server, so move the data to a 4.x
server first:

1. Stop Remembrances (after any pending `repair-v13` with v2.5.1).
2. Take a server-side backup: `surreal export` of every namespace and
   database, or a snapshot of the server's storage. `migrate-v4` does not back
   up a remote server.
3. Start a new SurrealDB 4.x server.
4. Copy the data, either with `migrate-v4`:

   ```bash
   REMEMBRANCES_MIGRATE_SOURCE_PASS=... REMEMBRANCES_MIGRATE_TARGET_PASS=... \
   remembrances-mcp migrate-v4 --source ws://old:8000 --target ws://new:8000 \
     --source-user root --target-user root --i-have-a-backup
   ```

   or by hand, with `surreal export` on the 3.x server and `surreal import`
   on the 4.x server, for each namespace and database.
5. Point `surrealdb-url` at the 4.x server and start Remembrances.

Two upstream caveats of export/import: table values in a 3.x dump are dropped,
and an import that hits any failure is rejected as a whole (HTTP 422).

### Passwords

`--source-pass` and `--target-pass` say **where** a password is, never the
password itself: `env:<VAR>` or `file:<path>` (the file must be mode 0600).
By default they read `REMEMBRANCES_MIGRATE_SOURCE_PASS` and
`REMEMBRANCES_MIGRATE_TARGET_PASS`. A literal password on the command line is
refused.

```bash
remembrances-mcp migrate-v4 ... --source-pass file:/run/secrets/surreal3-root
```

### What changes after the move

- **Schema migration v16** runs on the first start under 4.x. It records the
  engine major version in `schema_version` and rebuilds the full-text indexes,
  because SurrealDB 4 changed BM25 scoring.
- **Search scores change.** Full-text (BM25) scores differ from 3.x. Event
  search relevance is re-tuned (`0.4 * s/(s+1) + 0.6 * cosine`, always in
  [0, 1]); scores and, in some cases, the order of results differ from earlier
  releases.
- Schema migration v15 (team mode tables) also runs if it has not yet; see
  [Team mode](../team-mode/).

## Troubleshooting

### "this datastore is a RocksDB store written by SurrealDB 3.x ..."

```text
this datastore is a RocksDB store written by SurrealDB 3.x, which the SurrealDB 4 engine cannot open;
it was not modified. Run `remembrances-mcp migrate-v4 --source <db path> --target <new db path>` ...
```

`db-path` points at an embedded store created by v2.5.x or earlier with a plain
path. Nothing was changed. Run `migrate-v4` as described above and point
`db-path` at the new target.

### "this datastore was written by SurrealDB 3.x and cannot be opened ..."

A SurrealKV store written by 3.x. Same fix: `migrate-v4` (or, after a backup,
`migrate-v4 --in-place-experimental`).

### The Docker container stops with "This datastore was written by SurrealDB 3.x and this image runs SurrealDB 4"

The volume holds a 3.x store. Copy the command the container printed (it
matches its own paths), or use the [Docker commands](#in-docker) above.

### The server refuses a remote SurrealDB older than 4.0

Upgrade the server's data to 4.x following [External 3.x server](#external-3x-server),
then point `surrealdb-url` at the new server.

### `migrate-v4` refuses to start

- *not enough free disk*: free about 3.3 times the store size, or put
  `--work-dir` and `--target` on another filesystem.
- *the target exists*: `--target` must be a new path.
- *authentication refused on a local store*: pass `--source-user` and
  `--source-pass` with one of the store's root users.
- *literal password refused*: use `env:<VAR>` or `file:<0600 file>`.

## See also

- [Configuration](../configuration/) - every option
- [Team mode](../team-mode/) - one shared memory for a team
- [Troubleshooting](../troubleshooting/)
