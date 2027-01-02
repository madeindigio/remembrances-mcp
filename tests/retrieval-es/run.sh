#!/usr/bin/env bash
# Validate the data, start a throwaway in-memory SurrealDB (and llama-server when there is a local GGUF), run, clean up.
# Usage: ./run.sh [permissions] [short] [long] [scale]     (default: all)
# The work is a list of short steps, run in batches of about BATCH_SECONDS (120). STEP_PREFIX goes in front of each batch,
# for example a shared lock on a busy machine, so that other jobs can go in between:
#   STEP_PREFIX="flock /path/to/lock" ./run.sh
set -euo pipefail
cd "$(dirname "$0")"
python3 validate.py

export IMAGE="${IMAGE:-surrealdb/surrealdb:v4.0}" FILLER="${FILLER:-20000}" PYTHONDONTWRITEBYTECODE=1
free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
NAME="es-retrieval-bench-$$"; LLAMA_PID=""; TMP="$(mktemp -d)"
cleanup() {
  docker stop -t 2 "$NAME" >/dev/null 2>&1 || true
  if [ -n "$LLAMA_PID" ]; then kill "$LLAMA_PID" 2>/dev/null || true; wait "$LLAMA_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

# The product documents nomic-embed-text-v1.5.Q4_K_M.gguf. Nothing is downloaded: give its path in NOMIC_Q4_GGUF.
SERVER="${LLAMA_SERVER:-$(command -v llama-server || true)}"
if [ -n "${NOMIC_Q4_GGUF:-}" ] && [ -n "$SERVER" ]; then
  LPORT="$(free_port)"
  GGUF_SHA256="$(sha256sum "$NOMIC_Q4_GGUF" | cut -d' ' -f1)"; export GGUF_SHA256
  LD_LIBRARY_PATH="$(dirname "$SERVER"):${LD_LIBRARY_PATH:-}" nice -n 15 "$SERVER" -m "$NOMIC_Q4_GGUF" --embeddings --pooling mean \
    --host 127.0.0.1 --port "$LPORT" -c 2048 -b 2048 -ub 2048 -np 1 -t 4 >"$TMP/llama.log" 2>&1 &
  LLAMA_PID=$!
  for _ in $(seq 120); do curl -fs "http://127.0.0.1:$LPORT/health" >/dev/null 2>&1 && break; sleep 0.5; done
  curl -fs "http://127.0.0.1:$LPORT/health" >/dev/null || { cat "$TMP/llama.log"; exit 1; }
  export LLAMA_URL="http://127.0.0.1:$LPORT"
  LLAMA_VERSION="llama-server $(LD_LIBRARY_PATH="$(dirname "$SERVER"):${LD_LIBRARY_PATH:-}" "$SERVER" --version 2>&1 | sed -n 's/^version: *//p' | head -1)"; export LLAMA_VERSION
else
  echo "nomic Q4_K_M not measured: set NOMIC_Q4_GGUF and have llama-server on PATH (or LLAMA_SERVER)"
fi

SURREAL_PORT="$(free_port)"; export SURREAL_PORT
IMAGE_DIGEST="$(docker image inspect "$IMAGE" --format '{{index .RepoDigests 0}}' | sed 's/.*@//')"; export IMAGE_DIGEST
docker run -d --rm --pull never --name "$NAME" --cpus 4 --memory 10g -p "127.0.0.1:$SURREAL_PORT:8000" \
  -e SURREAL_HTTP_MAX_RPC_BODY_SIZE=64MiB -e SURREAL_HTTP_MAX_SQL_BODY_SIZE=64MiB \
  "$IMAGE" start --user root --pass root memory >/dev/null
for _ in $(seq 120); do curl -fs "http://127.0.0.1:$SURREAL_PORT/health" >/dev/null 2>&1 && break; sleep 0.5; done
export OMP_NUM_THREADS=2 OPENBLAS_NUM_THREADS=2
# Embeddings live in a temporary directory and are deleted at the end, unless a cache directory is given.
export BENCH_EMB_CACHE="${BENCH_EMB_CACHE:-$TMP}"
python3 bench.py list "$@" >"$TMP/steps"
while [ -s "$TMP/steps" ]; do
  rc=0
  # shellcheck disable=SC2086
  ${STEP_PREFIX:-} nice -n 15 python3 bench.py batch "$TMP/steps" || rc=$?
  if [ "$rc" -ne 0 ]; then echo "failed at step: $(head -1 "$TMP/steps")"; python3 bench.py report || true; exit "$rc"; fi
done
python3 bench.py report
