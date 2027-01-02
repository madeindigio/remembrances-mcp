"""Local embedding back ends, with the product's long-text handling (pkg/embedder/fulltext.go, chunking.go)."""
import hashlib, json, os
from pathlib import Path
import numpy as np
from .common import REPO, go_const, http

OLLAMA = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434")
LLAMA = os.environ.get("LLAMA_URL", "")  # set by run.sh when a local GGUF and llama-server exist
FULL = "pkg/embedder/fulltext.go"
PIECE, OVERLAP = go_const(FULL, "DefaultPieceSize"), go_const(FULL, "DefaultPieceOverlap")
OLLAMA_BUDGET, FILL = go_const(FULL, "OllamaCharBudget"), go_const(FULL, "tokenFillRatio")
SPACE = frozenset([9, 10, 11, 12, 13, 32, 0x85, 0xA0])  # unicode.IsSpace on a single byte


def chunk_text(text, size, overlap):
    """Port of embedder.ChunkText, byte based. Returns [(start, end, piece)] with byte offsets before trimming."""
    b = text.encode(); n = len(b)
    if n <= size:
        return [(0, n, text)]
    start_ok = lambda i: b[i] & 0xC0 != 0x80

    def boundary(start, end):
        if end >= n:
            return end
        e = end
        while e > start and not start_ok(e): e -= 1
        if e > start:
            return e
        e = end
        while e < n and not start_ok(e): e += 1
        return e

    def cut(start, end):
        for i in range(end - 1, start, -1):
            if b[i] in b".!?" and (i + 1 >= n or b[i + 1] in SPACE):
                return i + 1
        for i in range(end - 1, start, -1):
            if b[i] in SPACE:
                return i + 1
        return end

    out, start, last = [], 0, -1
    while start < n:
        end = min(start + size, n)
        if end < n:
            end = cut(start, end)
        end = boundary(start, end)
        if end == last:
            end = boundary(start, min(start + size, n))
        last = end
        piece = b[start:end].decode().strip()
        if piece:
            out.append((start, end, piece))
        if end >= n:
            break
        new = end - overlap
        if new <= start:
            new = end
        while new < end and not start_ok(new): new += 1
        start = new
    return out


BLOCK = 1000


class Model:
    def __init__(self, name, tag, doc_prefix="", query_prefix=""):
        self.name, self.tag, self.dp, self.qp, self.calls = name, tag, doc_prefix, query_prefix, 0
        self.cache = os.environ.get("BENCH_EMB_CACHE")  # run.sh points it to a temporary directory

    def raw(self, texts):
        """Unit vectors for texts that fit one call, cached by blocks for the length of a run when there is a cache."""
        return np.concatenate([self._block(texts[i:i + BLOCK]) for i in range(0, len(texts), BLOCK)])

    def _block(self, texts):
        f = None
        if self.cache:
            key = hashlib.sha256("\0".join([type(self).__name__, self.info()["digest"], *texts]).encode()).hexdigest()[:24]
            f = Path(self.cache) / f"{key}.npy"
            if f.exists():
                return np.load(f)
        vec = []
        for i in range(0, len(texts), 32):
            vec += self.call(texts[i:i + 32])
        a = np.array(vec, dtype=np.float32); a /= np.linalg.norm(a, axis=1, keepdims=True)
        if f:
            np.save(f, a)
        return a

    def docs(self, texts):
        return self.raw([self.dp + t for t in texts])

    def queries(self, texts):
        return self.raw([self.qp + t for t in texts])

    def whole(self, text):
        """FullTextEmbedder.EmbedQuery: one call when it fits, otherwise the length-weighted mean of its parts."""
        size = self.split_size(text)
        if size is None:
            return self.raw([text])[0]
        parts = [p for _, _, p in chunk_text(text, size, 0)]
        v = (self.raw(parts) * np.array([[len(p.encode())] for p in parts])).sum(0)
        return v / np.linalg.norm(v)


class Ollama(Model):
    def call(self, texts):
        # truncate=false: a text that does not fit is an error, never a silent cut.
        return json.loads(http(OLLAMA + "/api/embed", json.dumps({"model": self.tag, "input": texts, "truncate": False}).encode(),
                               {"Content-Type": "application/json"}))["embeddings"]

    def split_size(self, text):
        return None if len(text.encode()) <= OLLAMA_BUDGET else OLLAMA_BUDGET

    def info(self):
        if not hasattr(self, "_info"):
            m = next(m for m in json.loads(http(OLLAMA + "/api/tags"))["models"] if m["name"] == self.tag)
            self._info = dict(backend="Ollama-compatible API " + json.loads(http(OLLAMA + "/api/version"))["version"], model=self.tag, digest=m["digest"],
                              quantization=m["details"]["quantization_level"])
        return self._info


class LlamaServer(Model):
    LIMIT = go_const("pkg/embedder/gguf.go", "DefaultGGUFMaxTokens")

    def call(self, texts):
        d = json.loads(http(LLAMA + "/v1/embeddings", json.dumps({"input": texts}).encode(), {"Content-Type": "application/json"}))["data"]
        return [x["embedding"] for x in sorted(d, key=lambda x: x["index"])]

    def split_size(self, text):
        n = len(json.loads(http(LLAMA + "/tokenize", json.dumps({"content": text, "add_special": True}).encode(), {"Content-Type": "application/json"}))["tokens"])
        return None if n <= self.LIMIT else max(16, int(self.LIMIT * FILL * len(text.encode()) / n))

    def info(self):
        return dict(backend=os.environ.get("LLAMA_VERSION", "llama-server"), model=self.tag, digest="sha256:" + os.environ.get("GGUF_SHA256", "unknown"),
                    quantization="Q4_K_M")


def models():
    """Model name -> back end. nomic_q4 is the file the product documents; it exists only when run.sh found it."""
    ms = [Ollama("nomic", "nomic-embed-text:latest"), Ollama("nomic_prefixed", "nomic-embed-text:latest", "search_document: ", "search_query: "),
          Ollama("bge_m3", "bge-m3:latest")]
    if LLAMA:
        ms.insert(1, LlamaServer("nomic_q4", "nomic-embed-text-v1.5.Q4_K_M.gguf"))
    return {m.name: m for m in ms}
