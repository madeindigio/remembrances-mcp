---
title: "Configuration"
linkTitle: "Configuration"
weight: 2
description: >
  Configure Remembrances according to your needs
---

## Configuration Methods

Remembrances can be configured using:

1. **YAML configuration file** (recommended)
2. **Environment variables**
3. **Command line flags**

Priority: CLI flags > Environment variables > YAML file > Default values

## YAML Configuration

Create a configuration file at:
- **Linux**: `~/.config/remembrances/config.yaml`
- **macOS**: `~/Library/Application Support/remembrances/config.yaml`

Or specify a custom path with `--config`:

```yaml
# Database configuration, only if using embedded SurrealDB, otherwise comment this line
db-path: "./remembrances.db"

# GGUF Embeddings (recommended for portability and privacy)
gguf-model-path: "./nomic-embed-text-v1.5.Q4_K_M.gguf"
gguf-threads: 8
gguf-gpu-layers: 32

# Alternative: Ollama, if you prefer to use Ollama for embeddings (uncomment the following lines, you will need to comment the previous GGUF ones)
# ollama-url: "http://localhost:11434"
# ollama-model: "nomic-embed-text"

# Alternative: OpenAI (if you prefer to use OpenAI embeddings API - less privacy, but easier to use and doesn't require powerful hardware)
# openai-key: "sk-..."
# openai-model: "text-embedding-3-large"

# Transport options
# MCP Streamable HTTP is the recommended network transport for MCP tools.
# Without authentication, bind a loopback address (127.0.0.1:3000) or enable team-mode:
# an unauthenticated listener on every interface is refused at startup.
mcp-http: false
mcp-http-addr: "3000"
mcp-http-endpoint: "/mcp"

# JSON HTTP API (useful for integration with other systems or agents that don't natively support MCP)
http: false
http-addr: ":8080"

# Knowledge base, path to the folder with markdown files to index and use as knowledge base, markdown files will also be generated for each web that Remembrances is required to save information in the knowledge base
knowledge-base: "./kb"
```

## Environment Variables

All options can be configured through environment variables with the `GOMEM_` prefix:

```bash
# GOMEM_DB_PATH: Path to the embedded SurrealDB database (default: ./remembrances.db)
export GOMEM_DB_PATH="./data.db"

# GOMEM_GGUF_MODEL_PATH: Path to the GGUF model file for embeddings (recommended for portability and privacy)
export GOMEM_GGUF_MODEL_PATH="./model.gguf"

# GOMEM_GGUF_THREADS: Number of threads to use for GGUF processing (0 = auto-detect)
export GOMEM_GGUF_THREADS=8

# GOMEM_GGUF_GPU_LAYERS: Number of GPU layers to offload for accelerated processing (0 = CPU only)
export GOMEM_GGUF_GPU_LAYERS=32

# GOMEM_OLLAMA_URL: Ollama server URL for embeddings (alternative to GGUF)
export GOMEM_OLLAMA_URL="http://localhost:11434"

# GOMEM_OLLAMA_MODEL: Ollama model to use for embeddings (e.g. nomic-embed-text)
export GOMEM_OLLAMA_MODEL="nomic-embed-text"

# GOMEM_OPENAI_KEY: OpenAI API key for embeddings (less privacy, but easier to use)
export GOMEM_OPENAI_KEY="sk-..."

# GOMEM_OPENAI_MODEL: OpenAI model for embeddings (e.g. text-embedding-3-large)
export GOMEM_OPENAI_MODEL="text-embedding-3-large"

# GOMEM_MCP_HTTP: Enable MCP Streamable HTTP transport (default: false)
export GOMEM_MCP_HTTP=false

# GOMEM_MCP_HTTP_ADDR: MCP Streamable HTTP server address (default: 3000, every interface)
export GOMEM_MCP_HTTP_ADDR="127.0.0.1:3000"

# GOMEM_MCP_HTTP_ENDPOINT: MCP Streamable HTTP endpoint path (default: /mcp)
export GOMEM_MCP_HTTP_ENDPOINT="/mcp"

# GOMEM_HTTP: Enable JSON HTTP API for integration with other systems (default: false)
export GOMEM_HTTP=false

# GOMEM_HTTP_ADDR: HTTP server address (default: :8080, every interface)
export GOMEM_HTTP_ADDR="127.0.0.1:8080"

# GOMEM_KNOWLEDGE_BASE: Path to the folder with markdown files for the knowledge base
export GOMEM_KNOWLEDGE_BASE="./kb"

# GOMEM_SURREALDB_URL: URL for remote SurrealDB instance (if not using embedded)
export GOMEM_SURREALDB_URL=""

# GOMEM_SURREALDB_USER: User for remote SurrealDB (default: root)
export GOMEM_SURREALDB_USER="root"

# GOMEM_SURREALDB_PASS: Password for remote SurrealDB (default: root)
export GOMEM_SURREALDB_PASS="root"

# GOMEM_TEAM_MODE: Enable team mode, one shared memory for every team token holder (default: false)
export GOMEM_TEAM_MODE=false

# GOMEM_INSECURE_NO_AUTH: Allow serving without auth on a non-loopback address (default: false)
export GOMEM_INSECURE_NO_AUTH=false

# GOMEM_TRUSTED_PROXIES: Reverse proxy addresses whose X-Forwarded-For is believed (default: empty)
export GOMEM_TRUSTED_PROXIES="172.30.42.10/32"
```

## Key Configuration Options

### Database (embedded or remote, you will need a SurrealDB server if using remote mode)

Remembrances runs on SurrealDB 4.x: the embedded engine is SurrealDB 4.0.1
(SurrealKV storage) and a remote server must be 4.x. Datastores written by
SurrealDB 3.x (v2.5.x and earlier) must be moved with `remembrances-mcp migrate-v4`
first; see [SurrealDB 4](../surrealdb/).

- `db-path`: Path to embedded SurrealDB (default: `./remembrances.db`). A plain path, `surrealkv://` and `file://` open SurrealKV
- `surrealdb-namespace` / `surrealdb-database`: Namespace and database (default: `test` / `test`)

And to access a remote SurrealDB 4.x instance (when set, it is used instead of `db-path`):
- `surrealdb-url`: URL for remote SurrealDB instance (e.g. `ws://localhost:8000`)
- `surrealdb-user`: Username (default: `root`)
- `surrealdb-pass`: Password (default: `root`)
- `surrealdb-start-cmd`: Command to start a SurrealDB server when the first connection fails (default: empty)

### GGUF Embeddings

- `gguf-model-path`: Path to the GGUF model file
- `gguf-threads`: Number of threads (0 = auto-detect)
- `gguf-gpu-layers`: GPU layers to offload (0 = CPU only)

### Embedding dimension

The schema's vector width is the width the embedding model produces. At
startup the server measures it with one probe embed and builds a new
datastore at that width; a datastore built at another width is refused
(`embedding-dimension-mismatch`) rather than padded or truncated.

- `embedding-dimension` (`GOMEM_EMBEDDING_DIMENSION`): set the width instead
  of probing (default `0`, measure). Use it when the embedder may be
  unreachable at startup; it must match what the model produces. Without it,
  a failed probe falls back to the width the datastore was built at.
- A code-specific model must produce the same width as the main model: the
  datastore holds one width, and different widths are refused at startup.

To switch to a model of another width, stop the server, take a backup
(`surreal export`) and re-embed the datastore with the new model configured:

```bash
remembrances-mcp reembed --dry-run   # per-table counts, writes nothing
remembrances-mcp reembed             # asks for confirmation (--yes to skip)
```

`reembed` reads the same configuration as the server. It re-embeds
memories, events and knowledge base chunks from their stored text and
rebuilds the vector indexes at the new width. Code embeddings are cleared
and the indexed files marked changed: run `code_index_project` for each
project afterwards. An interrupted run is resumable; until it finishes the
server refuses to start (`reembed-incomplete`).

### Vector search

A search compares every memory the caller may read when there are few of them,
and uses the vector index when there are many. Comparing them all never misses
one; the index is faster for a large share of a large datastore.

- `exact-search-max-rows` (`GOMEM_EXACT_SEARCH_MAX_ROWS`): how many readable
  rows are still compared one by one (default `10000`). `0` always uses the
  index.

New datastores build the vector indexes with parameters that find more of the
memories few others resemble, for example the ones in a language most of the
datastore is not in. A datastore created by version 3.1.1 or older keeps its
indexes, which still work but miss more: in a test with 100,000 memories and the
bge-m3 model, they found 92% of the nearest ones in a minority language, and new
indexes 98%. To build them again, stop the server and run:

```bash
remembrances-mcp rebuild-indexes --dry-run   # how many and how much memory, writes nothing
remembrances-mcp rebuild-indexes
```

It reads the same configuration as the server, changes no memory, and can be
interrupted and run again. For scale: 100,000 memories of 1,024 dimensions took
about two minutes and 2.4 GB more memory; 20,000 took five seconds and 300 MB.
A datastore on disk can take twice that memory.
The command says first how much it needs.

### Transport

- `mcp-http`: Enable MCP Streamable HTTP transport
- `mcp-http-addr`: MCP Streamable HTTP server address (default: `3000`, i.e. every interface)
- `mcp-http-endpoint`: MCP endpoint path (default: `/mcp`)
- `http`: Enable the HTTP JSON API (default: `false`)
- `http-addr`: HTTP JSON API address (default: `:8080`, i.e. every interface)

{{% alert title="Unauthenticated network listeners are refused" color="warning" %}}
An `mcp-http-addr` or `http-addr` that listens on every interface or on a
public address (`3000`, `:3000` and the `:8080` default included) is a startup
error when no auth provider is loaded. Bind a loopback address
(`127.0.0.1:3000`), enable `team-mode`, load an auth provider module, or set
`insecure-no-auth` to accept the risk. stdio mode is unaffected.
{{% /alert %}}

### Team mode and access control

See [Team Mode](../team-mode/) for the full guide.

| Option | Env var | Default | Meaning |
|---|---|---|---|
| `team-mode` | `GOMEM_TEAM_MODE` | `false` | One shared memory for every holder of a team token; needs `mcp-http` or `http` |
| `insecure-no-auth` | `GOMEM_INSECURE_NO_AUTH` | `false` | Allow serving without authentication on a non-loopback address |
| `admin-socket` | `GOMEM_ADMIN_SOCKET` | `admin.sock` next to the datastore | Unix socket the team CLI uses to reach the running server |
| `team-invites` | `GOMEM_TEAM_INVITES` | `members` | Who may create invites: `members` (any team token) or `admin-cli` (CLI only) |
| `team-redeem-rate` | `GOMEM_TEAM_REDEEM_RATE` | `5` | `POST /team/redeem` attempts per client IP per minute |
| `trusted-proxies` | `GOMEM_TRUSTED_PROXIES` | empty | Reverse proxy addresses or CIDRs whose `X-Forwarded-For` is believed (comma separated in the env); list only the proxy's own addresses |
| `require-principal` | `GOMEM_REQUIRE_PRINCIPAL` | `false` | Refuse storage calls without a principal instead of falling back to the legacy identity (also refuses the stdio local user) |
| `code-tools-roots` | `GOMEM_CODE_TOOLS_ROOTS` | empty | Comma-separated absolute directories a tenant's code projects may live under; empty disables code indexing, watch and edit tools for tenants |

```yaml
# Shared team memory behind a TLS proxy
team-mode: true
mcp-http: true
mcp-http-addr: ":3000"
http: true
http-addr: ":8080"
trusted-proxies: ["172.30.42.10/32"]
```

## Example Configurations

### Local GGUF with GPU

```yaml
gguf-model-path: "./nomic-embed-text-v1.5.Q4_K_M.gguf"
gguf-threads: 8
gguf-gpu-layers: 32
db-path: "./remembrances.db"
```

### Ollama Integration

```yaml
ollama-url: "http://localhost:11434"
ollama-model: "nomic-embed-text"
db-path: "./remembrances.db"
```

### HTTP API Mode

```yaml
http: true
http-addr: "127.0.0.1:8080"   # or ":8080" with team-mode: true
```

### Code-Specific Embedding Models

For optimal code search results when using the [Code Indexing](/docs/code-indexing/) feature, you can configure a dedicated embedding model specialized for code:

```yaml
# Use the same provider options as the main embedder
# GGUF (recommended for local, privacy-focused deployments)
code-gguf-model-path: "./coderankembed.Q4_K_M.gguf"

# OR Ollama
# code-ollama-model: "jina/jina-embeddings-v3"

# OR OpenAI
# code-openai-model: "text-embedding-3-large"
```

**Recommended Code Embedding Models:**

| Provider | Model | Notes |
|----------|-------|-------|
| GGUF | CodeRankEmbed (Q4_K_M) | Best for local, privacy-focused code search |
| Ollama | jina-embeddings-v3 | Good balance of quality and speed |
| OpenAI | text-embedding-3-large | High quality, cloud-based |

**Fallback Behavior:** If a code-specific model is not configured, Remembrances automatically uses your default embedding model for code indexing.

**Environment Variables:**
```bash
export GOMEM_CODE_GGUF_MODEL_PATH="./coderankembed.Q4_K_M.gguf"
export GOMEM_CODE_OLLAMA_MODEL="jina/jina-embeddings-v3"
export GOMEM_CODE_OPENAI_MODEL="text-embedding-3-large"
```

### Configuration through CLI parameters

You have all the above configuration available through command line flags. Check the help with:

```bash
remembrances-mcp --help
```
