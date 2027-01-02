package embedder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/madeindigio/remembrances-mcp/v2/internal/llama"
)

// DefaultGGUFMaxTokens is the default cap on tokens per GGUF embedding call.
// The context is min(model training context, cap); nomic-embed-text-v1.5 is
// trained with 2048.
const DefaultGGUFMaxTokens = 2048

// ggufSpecialTokenReserve is kept free for the BOS/EOS/CLS/SEP tokens the
// tokenizer adds when the byte budget is used instead of a token count.
const ggufSpecialTokenReserve = 16

// GGUFEmbedder implements Embedder using local GGUF models via llama.cpp.
//
// It embeds exactly the text it is given: nothing is truncated. A text with
// more tokens than the context holds fails with llama.ErrTooManyTokens (the
// shim refuses it before decoding); FullTextEmbedder splits such texts.
type GGUFEmbedder struct {
	model     *llama.Model
	modelPath string
	dimension int
	threads   int
	gpuLayers int

	// maxTokens is the context size: the most tokens one call takes.
	maxTokens int
	// maxChars is a byte budget that always fits in maxTokens without
	// counting tokens (a tokenizer emits at most one token per byte, plus
	// special tokens). Used when the shim cannot count tokens.
	maxChars int

	mu sync.Mutex // Protects access to the model/context
}

// GGUFConfig holds configuration for the GGUF embedder.
type GGUFConfig struct {
	ModelPath string // Path to the GGUF model file
	Threads   int    // Threads to use (<=0 uses a reasonable default)
	GPULayers int    // GPU layers to offload (0 = CPU only)
	// MaxTokens caps tokens per call; <=0 reads GOMEM_GGUF_MAX_TOKENS, then
	// falls back to DefaultGGUFMaxTokens.
	MaxTokens int
	// Pooling is mean, cls or last; "" is mean. It does not follow the model
	// file by itself, because a store may hold vectors built another way: see
	// WantedGGUFPooling.
	Pooling string
}

// NewGGUFEmbedder creates a new GGUFEmbedder with the default token cap
// (GOMEM_GGUF_MAX_TOKENS when set).
func NewGGUFEmbedder(modelPath string, threads, gpuLayers int) (*GGUFEmbedder, error) {
	return NewGGUFEmbedderFromConfig(GGUFConfig{ModelPath: modelPath, Threads: threads, GPULayers: gpuLayers})
}

// resolveGGUFMaxTokens returns the configured cap, the env override or the default.
func resolveGGUFMaxTokens(configured int) int {
	if configured > 0 {
		return configured
	}
	if v := getEnvInt("GOMEM_GGUF_MAX_TOKENS", 0); v > 0 {
		return v
	}
	return DefaultGGUFMaxTokens
}

// NewGGUFEmbedderFromConfig creates a GGUF embedder from a config struct.
func NewGGUFEmbedderFromConfig(cfg GGUFConfig) (*GGUFEmbedder, error) {
	if cfg.ModelPath == "" {
		return nil, fmt.Errorf("model path is required")
	}

	threads := cfg.Threads
	if threads <= 0 {
		threads = 8
	}
	maxTokensCap := resolveGGUFMaxTokens(cfg.MaxTokens)
	pooling, ok := ggufPoolings[cfg.Pooling]
	if !ok {
		return nil, fmt.Errorf("unknown GGUF pooling %q: use mean, cls or last", cfg.Pooling)
	}

	// Context, batch and ubatch are all min(n_ctx_train, cap): a non-causal
	// embedding model must see the whole sequence in one ubatch.
	model, err := llama.LoadModel(context.Background(), cfg.ModelPath, llama.Options{
		Threads:      threads,
		ThreadsBatch: threads,
		GPULayers:    cfg.GPULayers,
		MaxTokens:    uint32(maxTokensCap),
		Pooling:      pooling,
		Attention:    llama.AttentionNonCausal,
		Normalize:    2,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to load GGUF model from %s: %w", cfg.ModelPath, err)
	}

	maxTokens := int(model.UBatchSize())
	maxChars := maxTokens - ggufSpecialTokenReserve
	if maxChars < 1 {
		maxChars = 1
	}

	embedder := &GGUFEmbedder{
		model:     model,
		modelPath: cfg.ModelPath,
		dimension: model.Dimension(),
		threads:   threads,
		gpuLayers: cfg.GPULayers,
		maxTokens: maxTokens,
		maxChars:  maxChars,
	}

	slog.Info("GGUF embedder initialized",
		"context_tokens", maxTokens,
		"train_context_tokens", model.NCtxTrain(),
		"max_tokens_cap", maxTokensCap,
		"token_counting", model.CanCountTokens(),
		"pooling", cmp.Or(cfg.Pooling, PoolingMean),
		"dimension", embedder.dimension)

	return embedder, nil
}

// ggufMaxBatch is the most texts one EmbedDocuments call processes at a
// time. Larger calls are processed in runs of this size.
const ggufMaxBatch = 10

// MaxBatch reports the batch size EmbedDocuments works in (BatchLimiter), so
// FullTextEmbedder sends at most this many texts per call.
func (g *GGUFEmbedder) MaxBatch() int { return ggufMaxBatch }

// EmbedDocuments generates embeddings for a batch of texts, in runs of
// MaxBatch. Individual failures leave a nil entry (FullTextEmbedder retries
// those one by one); the call fails only when every text fails.
func (g *GGUFEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return [][]float32{}, nil
	}
	if len(texts) <= ggufMaxBatch {
		return g.embedBatch(ctx, texts)
	}
	result := make([][]float32, 0, len(texts))
	allFailed := true
	var lastErr error
	for start := 0; start < len(texts); start += ggufMaxBatch {
		end := start + ggufMaxBatch
		if end > len(texts) {
			end = len(texts)
		}
		vecs, err := g.embedBatch(ctx, texts[start:end])
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			vecs = make([][]float32, end-start)
		} else {
			allFailed = false
		}
		result = append(result, vecs...)
	}
	if allFailed {
		return nil, lastErr
	}
	return result, nil
}

// embedBatch embeds at most ggufMaxBatch texts sequentially.
func (g *GGUFEmbedder) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	result := make([][]float32, len(texts))
	var lastError error
	failedCount := 0

	// Process sequentially; llama.cpp handles parallelism internally.
	for i, text := range texts {
		// Check context cancellation
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		if text == "" {
			slog.Warn("Empty text at index, skipping", "index", i)
			lastError = fmt.Errorf("text cannot be empty")
			failedCount++
			continue
		}

		embedding, err := g.embedSingle(ctx, text)
		if err != nil {
			// Log the error but CONTINUE processing other texts
			slog.Error("Failed to embed document, continuing with next",
				"index", i,
				"error", err,
				"text_length", len(text))
			lastError = err
			failedCount++
			// Set nil embedding for failed item
			result[i] = nil
			continue
		}

		result[i] = embedding
	}

	// If ALL embeddings failed, return error
	if failedCount == len(texts) {
		return nil, fmt.Errorf("all %d embeddings failed, last error: %w", failedCount, lastError)
	}

	// If SOME embeddings failed, log warning but return partial results
	if failedCount > 0 {
		slog.Warn("Some embeddings failed but continuing",
			"failed_count", failedCount,
			"total_count", len(texts),
			"success_rate", fmt.Sprintf("%.1f%%", float64(len(texts)-failedCount)/float64(len(texts))*100))
	}

	return result, nil
}

// EmbedQuery generates an embedding for a single text query.
// This function includes error recovery and detailed logging.
func (g *GGUFEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	if text == "" {
		return nil, fmt.Errorf("text cannot be empty")
	}

	embedding, err := g.embedSingle(ctx, text)
	if err != nil {
		slog.Error("Failed to embed query",
			"error", err,
			"text_length", len(text))
		return nil, err
	}

	return embedding, nil
}

// embedSingle generates an embedding for a single text.
// A mutex is used to ensure the underlying llama context is accessed safely.
// This function includes panic recovery to prevent crashes from propagating.
func (g *GGUFEmbedder) embedSingle(ctx context.Context, text string) (embeddings []float32, err error) {
	// Recover from panics to prevent program termination
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			slog.Error("CRITICAL: Panic recovered in embedSingle",
				"panic", r,
				"text_length", len(text),
				"stack", string(stack))
			err = fmt.Errorf("panic recovered during embedding: %v", r)
			embeddings = nil
		}
	}()

	g.mu.Lock()
	defer g.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	if len(text) == 0 {
		return nil, fmt.Errorf("empty text provided")
	}

	if g.model == nil {
		return nil, fmt.Errorf("model is nil")
	}

	embeddings, err = g.model.Embed(ctx, text, g.threads)
	if err != nil {
		if errors.Is(err, llama.ErrTooManyTokens) {
			// Expected for long texts: FullTextEmbedder splits and retries.
			return nil, fmt.Errorf("failed to generate embeddings: %w", err)
		}
		slog.Error("Failed to generate embeddings",
			"error", err,
			"text_length", len(text),
			"max_tokens", g.maxTokens)
		return nil, fmt.Errorf("failed to generate embeddings: %w", err)
	}

	if g.dimension == 0 && len(embeddings) > 0 {
		g.dimension = len(embeddings)
	}

	return embeddings, nil
}

// Dimension returns the embedding vector dimension.
func (g *GGUFEmbedder) Dimension() int {
	// If not detected yet, try to infer it.
	if g.dimension == 0 {
		// Generate a test embedding to detect the dimension.
		testEmbed, err := g.embedSingle(context.Background(), "test")
		if err == nil && len(testEmbed) > 0 {
			g.dimension = len(testEmbed)
		} else {
			// Common fallback for many embedding models.
			return 768
		}
	}
	return g.dimension
}

// MaxTokens returns the context size: the most tokens one call can take.
func (g *GGUFEmbedder) MaxTokens() int {
	return g.maxTokens
}

// TokenLimit is MaxTokens; it lets FullTextEmbedder size pieces by tokens.
func (g *GGUFEmbedder) TokenLimit() int {
	return g.maxTokens
}

// MaxChars returns a byte length that always fits in one call without
// counting tokens (MaxTokens minus room for special tokens).
func (g *GGUFEmbedder) MaxChars() int {
	return g.maxChars
}

// CountTokens returns how many tokens text produces with the model's
// tokenizer. It fails with llama.ErrTokenCountUnsupported on an older shim.
func (g *GGUFEmbedder) CountTokens(text string) (int, error) {
	g.mu.Lock()
	model := g.model
	g.mu.Unlock()
	if model == nil {
		return 0, fmt.Errorf("model is nil")
	}
	return model.CountTokens(text)
}

// Close releases model resources.
func (g *GGUFEmbedder) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.model != nil {
		_ = g.model.Close()
		g.model = nil
	}
	return nil
}

// ModelPath returns the model file path.
func (g *GGUFEmbedder) ModelPath() string {
	return g.modelPath
}

// Threads returns the configured number of threads.
func (g *GGUFEmbedder) Threads() int {
	return g.threads
}

// GPULayers returns the configured number of GPU layers.
func (g *GGUFEmbedder) GPULayers() int {
	return g.gpuLayers
}
