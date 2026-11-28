// Package indexer provides embedding generation functionality.
package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// generateEmbeddings generates embeddings for symbols in batches
// This function continues processing even if some embeddings fail
func (idx *Indexer) generateEmbeddings(ctx context.Context, symbols []*treesitter.CodeSymbol) error {
	if len(symbols) == 0 {
		return nil
	}

	// Prepare texts for embedding
	texts := make([]string, 0, len(symbols))
	symbolIdxs := make([]int, 0, len(symbols))

	for i, sym := range symbols {
		text := idx.prepareSymbolText(sym)
		if text != "" {
			texts = append(texts, text)
			symbolIdxs = append(symbolIdxs, i)
		}
	}

	if len(texts) == 0 {
		return nil
	}

	totalFailed := 0
	totalProcessed := 0

	// Generate embeddings in batches
	for i := 0; i < len(texts); i += idx.config.EmbeddingBatchSize {
		end := i + idx.config.EmbeddingBatchSize
		if end > len(texts) {
			end = len(texts)
		}

		batch := texts[i:end]
		embeddings, err := idx.embedder.EmbedDocuments(ctx, batch)
		if err != nil {
			// Log error but continue with next batch
			slog.Warn("Failed to generate embeddings for batch, skipping",
				"batch_start", i,
				"batch_size", len(batch),
				"error", err)
			totalFailed += len(batch)
			totalProcessed += len(batch)
			continue
		}

		// Assign embeddings to symbols (skip nil embeddings from failures)
		for j, embedding := range embeddings {
			if embedding == nil {
				// This embedding failed, log and skip
				symIdx := symbolIdxs[i+j]
				slog.Warn("Skipping nil embedding for symbol",
					"symbol", symbols[symIdx].Name,
					"type", symbols[symIdx].SymbolType)
				totalFailed++
			} else {
				symIdx := symbolIdxs[i+j]
				symbols[symIdx].Embedding = embedding
			}
			totalProcessed++
		}
	}

	// Log summary
	if totalFailed > 0 {
		slog.Warn("Some embeddings failed during generation",
			"failed_count", totalFailed,
			"total_count", totalProcessed,
			"success_rate", fmt.Sprintf("%.1f%%", float64(totalProcessed-totalFailed)/float64(totalProcessed)*100))
	}

	// Only return error if ALL embeddings failed
	if totalFailed == totalProcessed && totalProcessed > 0 {
		return fmt.Errorf("all %d embeddings failed", totalFailed)
	}

	return nil
}

// prepareSymbolText creates the text representation for embedding: the
// symbol type and name, the signature and the docstring in full, and the
// source code when the symbol is small enough not to be chunked (a larger
// body is embedded piece by piece in code_chunks, processLargeSymbols).
// Nothing is cut: the embedder is a FullTextEmbedder (NewIndexer), which
// embeds a text that does not fit the model in pieces instead of
// truncating it.
func (idx *Indexer) prepareSymbolText(sym *treesitter.CodeSymbol) string {
	parts := []string{fmt.Sprintf("%s %s", sym.SymbolType, sym.Name)}
	if sym.Signature != "" {
		parts = append(parts, sym.Signature)
	}
	if sym.DocString != "" {
		parts = append(parts, sym.DocString)
	}
	if sym.SourceCode != "" && len(sym.SourceCode) < ChunkThreshold {
		parts = append(parts, sym.SourceCode)
	}
	return strings.Join(parts, "\n")
}

// generateChunkEmbeddings generates embeddings for chunks in batches
// This function continues processing even if some embeddings fail
func (idx *Indexer) generateChunkEmbeddings(ctx context.Context, chunks []*storage.CodeChunk) error {
	if len(chunks) == 0 {
		return nil
	}

	// Each chunk is embedded whole, with its symbol as context; the
	// FullTextEmbedder splits a text the model cannot take in one call.
	texts := make([]string, len(chunks))
	for i, chunk := range chunks {
		texts[i] = fmt.Sprintf("%s %s:\n%s", chunk.SymbolType, chunk.SymbolName, chunk.Content)
	}

	totalFailed := 0
	totalProcessed := 0

	// Generate embeddings in batches
	for i := 0; i < len(texts); i += idx.config.EmbeddingBatchSize {
		end := i + idx.config.EmbeddingBatchSize
		if end > len(texts) {
			end = len(texts)
		}

		batch := texts[i:end]
		embeddings, err := idx.embedder.EmbedDocuments(ctx, batch)
		if err != nil {
			// Log error but continue with next batch
			slog.Warn("Failed to generate chunk embeddings for batch, skipping",
				"batch_start", i,
				"batch_size", len(batch),
				"error", err)
			totalFailed += len(batch)
			totalProcessed += len(batch)
			continue
		}

		// Assign embeddings to chunks (skip nil embeddings from failures)
		for j, embedding := range embeddings {
			if embedding == nil {
				// This embedding failed, log and skip
				slog.Warn("Skipping nil embedding for chunk",
					"chunk_index", i+j,
					"symbol", chunks[i+j].SymbolName)
				totalFailed++
			} else {
				chunks[i+j].Embedding = embedding
			}
			totalProcessed++
		}
	}

	// Log summary
	if totalFailed > 0 {
		slog.Warn("Some chunk embeddings failed during generation",
			"failed_count", totalFailed,
			"total_count", totalProcessed,
			"success_rate", fmt.Sprintf("%.1f%%", float64(totalProcessed-totalFailed)/float64(totalProcessed)*100))
	}

	// Only return error if ALL embeddings failed
	if totalFailed == totalProcessed && totalProcessed > 0 {
		return fmt.Errorf("all %d chunk embeddings failed", totalFailed)
	}

	return nil
}
