package embedder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"

	"github.com/madeindigio/remembrances-mcp/v2/internal/llama"
)

// Per-provider byte budgets for one embedding call when the provider cannot
// count tokens. They assume a pessimistic ~2 bytes per token so code, numbers
// and non-Latin scripts stay under the limit too.
const (
	// OllamaCharBudget: langchaingo v0.1.13 calls the legacy /api/embeddings
	// endpoint without num_ctx, and the Ollama server silently truncates the
	// prompt to the model's num_ctx (2048 by default on older servers and for
	// nomic-embed-text, whose training context is 2048). 4096 bytes keeps each
	// piece under 2048 tokens, so nothing is cut server-side.
	OllamaCharBudget = 4096

	// OpenAICharBudget: text-embedding-3-* reject inputs over 8191 tokens with
	// an error (no silent truncation). 16000 bytes stays below that.
	// OpenAI-compatible servers with smaller models may have lower limits.
	OpenAICharBudget = 16000

	// DefaultCharBudget is used for embedders the factory does not know.
	DefaultCharBudget = 2000

	// minPieceChars stops the halving retry: a piece this short that still
	// does not fit is reported as an error.
	minPieceChars = 16

	// tokenFillRatio leaves headroom when sizing pieces from a token count,
	// because token density is not uniform across a text.
	tokenFillRatio = 0.85

	// DefaultPieceSize is the byte length of the search pieces EmbedPieces
	// cuts a long memory into (docs/adr/multi-piece-embeddings.md). It
	// matches the --chunk-size default the server configures pieces with:
	// small enough that one fact dominates its piece's vector (measured with
	// nomic-embed-text-v1.5: a buried fact scores 0.716 in its 800-byte
	// piece, 0.651 at 400 with overlap, 0.382 in the whole 3.1k text), far
	// below every model's context limit.
	DefaultPieceSize = 800

	// DefaultPieceOverlap is the overlap between consecutive pieces, so a
	// sentence cut at a piece boundary is whole in one of the two pieces.
	DefaultPieceOverlap = 100
)

// TokenCounter is implemented by embedders that can count tokens exactly
// (GGUFEmbedder). CountTokens may fail with llama.ErrTokenCountUnsupported,
// in which case the byte budget is used instead.
type TokenCounter interface {
	CountTokens(text string) (int, error)
	TokenLimit() int
}

// FullTextEmbedder makes sure the whole text contributes to its vector.
//
// A text that fits the inner embedder's limit (exact token count when the
// inner embedder offers one, otherwise a per-provider byte budget) is embedded
// in one call. A longer text is split with ChunkText (no overlap), each piece
// is embedded, and the vectors are averaged weighted by piece length and L2
// normalised. A piece rejected with llama.ErrTooManyTokens is halved and
// retried. If a piece still fails, the call fails: it never returns a vector
// computed from part of the text.
type FullTextEmbedder struct {
	inner      Embedder
	charBudget int

	// pieceBytes and pieceOverlap shape EmbedPieces (bytes).
	pieceBytes   int
	pieceOverlap int
}

// NewFullTextEmbedder wraps inner. charBudget is the byte length assumed to
// fit in one call when tokens cannot be counted (<=0 uses DefaultCharBudget).
// Wrapping an already wrapped embedder returns it unchanged.
func NewFullTextEmbedder(inner Embedder, charBudget int) Embedder {
	if inner == nil {
		return nil
	}
	if fe, ok := inner.(*FullTextEmbedder); ok {
		return fe
	}
	if charBudget <= 0 {
		charBudget = DefaultCharBudget
	}
	return &FullTextEmbedder{inner: inner, charBudget: charBudget,
		pieceBytes: DefaultPieceSize, pieceOverlap: DefaultPieceOverlap}
}

// Unwrap returns the wrapped embedder.
func (f *FullTextEmbedder) Unwrap() Embedder { return f.inner }

// Dimension returns the inner embedder's dimension.
func (f *FullTextEmbedder) Dimension() int { return f.inner.Dimension() }

// Close closes the inner embedder when it supports it.
func (f *FullTextEmbedder) Close() error {
	if c, ok := f.inner.(interface{ Close() error }); ok {
		return c.Close()
	}
	return nil
}

// EmbedQuery embeds the full query text.
func (f *FullTextEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	pieceSize, ok := f.pieceSize(text)
	if ok {
		vec, err := f.inner.EmbedQuery(ctx, text)
		if err == nil && len(vec) == 0 {
			return nil, fmt.Errorf("embedder returned no vector for the query")
		}
		if err == nil || !errors.Is(err, llama.ErrTooManyTokens) {
			return vec, err
		}
		// The estimate was wrong (byte budget on a shim that refuses): split.
		pieceSize = len(text) / 2
	}
	return f.embedSplit(ctx, text, pieceSize, f.queryOne)
}

// BatchLimiter is implemented by embedders that refuse more than MaxBatch
// texts in one EmbedDocuments call (GGUFEmbedder). FullTextEmbedder cuts its
// inner calls to that size. MaxBatch <= 0 means no limit.
type BatchLimiter interface {
	MaxBatch() int
}

// EmbedDocuments embeds every text in full. Texts that fit go to the inner
// embedder in batches no larger than its MaxBatch (keeping its per-item
// behaviour); longer texts are split. A missing or empty vector for a text is
// retried on its own (and split when the model refuses it as too long); a
// text that still cannot be embedded fails the whole call.
func (f *FullTextEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return [][]float32{}, nil
	}

	result := make([][]float32, len(texts))
	var fitIdx []int
	long := map[int]int{} // index -> piece size (0: retry whole, then split)
	for i, t := range texts {
		if size, ok := f.pieceSize(t); ok {
			fitIdx = append(fitIdx, i)
		} else {
			long[i] = size
		}
	}

	batch := len(fitIdx)
	if bl, ok := f.inner.(BatchLimiter); ok && bl.MaxBatch() > 0 && bl.MaxBatch() < batch {
		batch = bl.MaxBatch()
	}
	for start := 0; start < len(fitIdx); start += batch {
		end := start + batch
		if end > len(fitIdx) {
			end = len(fitIdx)
		}
		idx := fitIdx[start:end]
		batchTexts := make([]string, len(idx))
		for j, i := range idx {
			batchTexts[j] = texts[i]
		}
		vecs, err := f.inner.EmbedDocuments(ctx, batchTexts)
		if err != nil {
			if !errors.Is(err, llama.ErrTooManyTokens) {
				return nil, err
			}
			// Some text was larger than estimated: embed each on its own.
			for _, i := range idx {
				long[i] = 0
			}
			continue
		}
		if len(vecs) != len(idx) {
			return nil, fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(idx))
		}
		for j, i := range idx {
			if len(vecs[j]) == 0 {
				// The inner embedder skipped this item (a partial batch
				// failure): embed it on its own so its error surfaces.
				long[i] = 0
				continue
			}
			result[i] = vecs[j]
		}
	}

	for i, size := range long {
		if size == 0 {
			vec, err := f.docOne(ctx, texts[i])
			if err == nil {
				result[i] = vec
				continue
			}
			if !errors.Is(err, llama.ErrTooManyTokens) {
				return nil, err
			}
			size = len(texts[i]) / 2
		}
		vec, err := f.embedSplit(ctx, texts[i], size, f.docOne)
		if err != nil {
			return nil, err
		}
		result[i] = vec
	}
	return result, nil
}

func (f *FullTextEmbedder) queryOne(ctx context.Context, text string) ([]float32, error) {
	return f.inner.EmbedQuery(ctx, text)
}

func (f *FullTextEmbedder) docOne(ctx context.Context, text string) ([]float32, error) {
	vecs, err := f.inner.EmbedDocuments(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 || len(vecs[0]) == 0 {
		return nil, fmt.Errorf("embedder returned no vector for a text piece")
	}
	return vecs[0], nil
}

// pieceSize reports whether text fits in one call and, when it does not, the
// byte size to split it into.
func (f *FullTextEmbedder) pieceSize(text string) (int, bool) {
	if tc, ok := f.inner.(TokenCounter); ok && tc.TokenLimit() > 0 {
		n, err := tc.CountTokens(text)
		if err == nil {
			limit := tc.TokenLimit()
			if n <= limit {
				return 0, true
			}
			// Bytes per token observed in this text, scaled to the limit.
			size := int(float64(limit) * tokenFillRatio * float64(len(text)) / float64(n))
			if size < minPieceChars {
				size = minPieceChars
			}
			return size, false
		}
		// Token counting unavailable: the inner embedder publishes a safe
		// byte budget through MaxChars when it has one.
		if mc, ok := f.inner.(interface{ MaxChars() int }); ok && mc.MaxChars() > 0 {
			if len(text) <= mc.MaxChars() {
				return 0, true
			}
			return mc.MaxChars(), false
		}
	}
	if len(text) <= f.charBudget {
		return 0, true
	}
	return f.charBudget, false
}

type embedOneFunc func(ctx context.Context, text string) ([]float32, error)

// embedSplit splits text into pieces of at most size bytes, embeds them all
// and returns their length-weighted, L2-normalised mean.
func (f *FullTextEmbedder) embedSplit(ctx context.Context, text string, size int, one embedOneFunc) ([]float32, error) {
	if size < minPieceChars {
		size = minPieceChars
	}
	pieces := ChunkText(text, size, 0)

	var sum []float64
	var totalWeight float64
	embedded := 0
	for _, p := range pieces {
		n, err := f.accumulate(ctx, p, one, &sum, &totalWeight)
		if err != nil {
			return nil, err
		}
		embedded += n
	}
	if embedded == 0 || totalWeight == 0 {
		return nil, fmt.Errorf("text produced no embeddable pieces")
	}

	slog.Info("Embedded long text in pieces",
		"text_length", len(text),
		"pieces", embedded,
		"piece_size", size)

	return normalizeMean(sum)
}

// accumulate embeds piece and adds its weighted vector to sum, halving the
// piece on llama.ErrTooManyTokens. Returns the number of pieces embedded.
func (f *FullTextEmbedder) accumulate(ctx context.Context, piece string, one embedOneFunc, sum *[]float64, totalWeight *float64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	vec, err := one(ctx, piece)
	if err != nil {
		if !errors.Is(err, llama.ErrTooManyTokens) {
			return 0, err
		}
		if len(piece) <= minPieceChars {
			return 0, fmt.Errorf("text piece of %d bytes does not fit the model context: %w", len(piece), err)
		}
		halves := ChunkText(piece, (len(piece)+1)/2, 0)
		if len(halves) < 2 {
			return 0, fmt.Errorf("text piece of %d bytes cannot be split further: %w", len(piece), err)
		}
		total := 0
		for _, h := range halves {
			n, err := f.accumulate(ctx, h, one, sum, totalWeight)
			if err != nil {
				return 0, err
			}
			total += n
		}
		return total, nil
	}
	if len(vec) == 0 {
		return 0, fmt.Errorf("embedder returned an empty vector for a text piece")
	}
	if *sum == nil {
		*sum = make([]float64, len(vec))
	} else if len(*sum) != len(vec) {
		return 0, fmt.Errorf("embedder returned vectors of different widths (%d and %d)", len(*sum), len(vec))
	}
	w := float64(len(piece))
	for i, v := range vec {
		(*sum)[i] += w * float64(v)
	}
	*totalWeight += w
	return 1, nil
}

// normalizeMean L2-normalises the weighted sum (dividing by the total weight
// first would not change the direction). A zero (or non-finite) sum has no
// direction and is an error: normalising it would give a zero or NaN vector.
func normalizeMean(sum []float64) ([]float32, error) {
	var norm float64
	for _, v := range sum {
		norm += v * v
	}
	norm = math.Sqrt(norm)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, fmt.Errorf("the piece vectors of a long text average to a vector without direction (norm %v)", norm)
	}
	out := make([]float32, len(sum))
	for i, v := range sum {
		out[i] = float32(v / norm)
	}
	return out, nil
}

// PieceEmbedder is implemented by embedders that can return one vector per
// search piece of a long text (FullTextEmbedder). The memory write paths
// store those vectors next to the whole-text vector, so a long memory is
// found by its best-matching piece (docs/adr/multi-piece-embeddings.md).
type PieceEmbedder interface {
	// EmbedPieces returns one vector per piece of text, in text order, or
	// nil when the text fits one piece (the whole-text vector is enough).
	// asQuery selects EmbedQuery for every piece, otherwise EmbedDocuments,
	// so the pieces are embedded the way the whole text is.
	EmbedPieces(ctx context.Context, text string, asQuery bool) ([][]float32, error)
	// PieceSize is the byte length above which a text has pieces.
	PieceSize() int
}

// SetPieceSize sets the piece size and overlap EmbedPieces uses, in bytes.
// Values below 1 (size) or 0 (overlap) keep the current setting. Pieces only
// affect texts written afterwards; `remembrances-mcp reembed` rebuilds the
// pieces of stored memories and events whose piece count differs from the
// new cut (PieceCount).
func (f *FullTextEmbedder) SetPieceSize(size, overlap int) {
	if size >= minPieceChars {
		f.pieceBytes = size
	}
	if overlap >= 0 {
		f.pieceOverlap = overlap
	}
	if f.pieceOverlap >= f.pieceBytes {
		f.pieceOverlap = f.pieceBytes / 4
	}
}

// PieceSize returns the byte length above which a text has pieces.
func (f *FullTextEmbedder) PieceSize() int { return f.pieceBytes }

// EmbedPieces implements PieceEmbedder. The pieces are cut with ChunkText at
// the piece size, never above what the model accepts in one call, and every
// piece goes through the full-text path (a piece the model still refuses is
// split and averaged, never cut), so no part of the text is lost. Any piece
// failing fails the call: a partial piece set is never returned.
func (f *FullTextEmbedder) EmbedPieces(ctx context.Context, text string, asQuery bool) ([][]float32, error) {
	pieces, size := f.cutPieces(text)
	if len(pieces) == 0 {
		return nil, nil
	}

	var vecs [][]float32
	if asQuery {
		vecs = make([][]float32, 0, len(pieces))
		for _, p := range pieces {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			v, err := f.EmbedQuery(ctx, p)
			if err != nil {
				return nil, err
			}
			vecs = append(vecs, v)
		}
	} else {
		var err error
		if vecs, err = f.EmbedDocuments(ctx, pieces); err != nil {
			return nil, err
		}
	}
	if len(vecs) != len(pieces) {
		return nil, fmt.Errorf("embedder returned %d vectors for %d text pieces", len(vecs), len(pieces))
	}
	for _, v := range vecs {
		if len(v) == 0 {
			return nil, fmt.Errorf("embedder returned an empty vector for a text piece")
		}
	}
	slog.Debug("Embedded search pieces", "text_length", len(text), "pieces", len(vecs), "piece_size", size)
	return vecs, nil
}

// cutPieces cuts text into the search pieces EmbedPieces embeds and returns
// them with the piece size used; nil when the text fits one piece.
func (f *FullTextEmbedder) cutPieces(text string) ([]string, int) {
	size := f.pieceBytes
	if size < minPieceChars {
		size = DefaultPieceSize
	}
	if len(text) <= size {
		return nil, size
	}
	if limit, fits := f.pieceSize(text); !fits && limit > 0 && limit < size {
		size = limit
	}
	overlap := f.pieceOverlap
	if overlap >= size {
		overlap = size / 4
	}
	return ChunkText(text, size, overlap), size
}

// PieceCount returns how many search pieces EmbedPieces cuts text into, 0
// when the text fits one piece. It embeds nothing.
func (f *FullTextEmbedder) PieceCount(text string) int {
	pieces, _ := f.cutPieces(text)
	return len(pieces)
}

// PieceCountOf returns how many search pieces EmbedPieces(e, text) builds,
// 0 when the text fits one piece.
func PieceCountOf(e Embedder, text string) int {
	if e == nil {
		return 0
	}
	if pc, ok := e.(interface{ PieceCount(string) int }); ok {
		return pc.PieceCount(text)
	}
	return NewFullTextEmbedder(e, 0).(*FullTextEmbedder).PieceCount(text)
}

// EmbedPieces returns the search-piece vectors of text through e: e's own
// EmbedPieces when it has one, otherwise a FullTextEmbedder around e with the
// default piece size. It returns nil when the text fits one piece.
func EmbedPieces(ctx context.Context, e Embedder, text string, asQuery bool) ([][]float32, error) {
	if e == nil {
		return nil, nil
	}
	if pe, ok := e.(PieceEmbedder); ok {
		return pe.EmbedPieces(ctx, text, asQuery)
	}
	return NewFullTextEmbedder(e, 0).(*FullTextEmbedder).EmbedPieces(ctx, text, asQuery)
}

// PieceSizeOf returns the piece size e cuts texts at (DefaultPieceSize when e
// does not cut pieces itself; EmbedPieces then wraps it with the default).
func PieceSizeOf(e Embedder) int {
	if pe, ok := e.(PieceEmbedder); ok && pe.PieceSize() > 0 {
		return pe.PieceSize()
	}
	return DefaultPieceSize
}

// ConfigurePieces sets the piece size and overlap of e when it is a
// FullTextEmbedder (every embedder the factory builds is).
func ConfigurePieces(e Embedder, size, overlap int) {
	if fe, ok := e.(*FullTextEmbedder); ok {
		fe.SetPieceSize(size, overlap)
	}
}
