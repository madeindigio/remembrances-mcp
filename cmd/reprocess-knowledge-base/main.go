package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/madeindigio/remembrances-mcp/v2/internal/kbindex"
	"github.com/madeindigio/remembrances-mcp/v2/internal/kbmeta"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	embedderpkg "github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Println("Usage: reprocess-knowledge-base <kb-path> <gguf-model-path>")
		fmt.Println("Example: ./reprocess-knowledge-base .serena/memories /www/Remembrances/nomic-embed-text-v1.5.Q4_K_M.gguf")
		os.Exit(1)
	}

	kbPath := os.Args[1]
	modelPath := os.Args[2]

	// A maintenance command has no user, so it runs as the service principal:
	// with require_principal on, a context with no identity is refused by
	// every storage call, and the documents this command writes must land in
	// the same scope the knowledge-base watcher writes to.
	ctx := storage.ServiceContext(context.Background())

	// Create storage
	cfg := &storage.ConnectionConfig{
		DBPath:    "surrealkv://~/www/MCP/remembrances-mcp/remembrances.db",
		Namespace: "test",
		Database:  "test",
	}

	store := storage.NewSurrealDBStorage(cfg)
	if err := store.Connect(ctx); err != nil {
		log.Fatal("Failed to connect to storage:", err)
	}
	defer store.Close()
	// The documents go to kb_doc (schema v17): apply the same migrations the
	// server applies at startup, so a store the server has not opened since
	// the upgrade still works.
	if err := store.InitializeSchema(ctx); err != nil {
		log.Fatal("Failed to initialize the schema:", err)
	}

	// Create embedder
	// The chunks must be pooled as the vectors of the store are.
	pooling, err := store.ReadPooling(ctx)
	if err != nil {
		log.Fatal("Failed to read the pooling of the store:", err)
	}
	gguf, err := embedderpkg.NewGGUFEmbedderFromConfig(embedderpkg.GGUFConfig{
		ModelPath: modelPath, GPULayers: 32, Pooling: pooling.Text, // threads: auto
	})
	if err != nil {
		log.Fatal("Failed to create embedder:", err)
	}
	defer gguf.Close()
	// Embed every text in full, as the server does: a text the model cannot
	// take in one call is split and averaged, never cut.
	emb := embedderpkg.NewFullTextEmbedder(gguf, gguf.MaxChars())

	fmt.Printf("Scanning knowledge base: %s\n", kbPath)

	// Find all .md files
	var files []string
	err = filepath.Walk(kbPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(strings.ToLower(info.Name()), ".md") {
			files = append(files, path)
		}
		return nil
	})

	if err != nil {
		log.Fatal("Failed to scan kb directory:", err)
	}

	fmt.Printf("Found %d markdown files\n\n", len(files))

	// Process each file
	for i, fullPath := range files {
		rel, _ := filepath.Rel(kbPath, fullPath)
		fmt.Printf("[%d/%d] Processing: %s\n", i+1, len(files), rel)

		// Read file
		content, err := os.ReadFile(fullPath)
		if err != nil {
			log.Printf("  ✗ Failed to read: %v\n", err)
			continue
		}
		raw := string(content)
		if strings.TrimSpace(raw) == "" {
			fmt.Println("  - Skipped: empty file")
			continue
		}
		fileInfo, err := os.Stat(fullPath)
		if err != nil {
			log.Printf("  ✗ Failed to stat: %v\n", err)
			continue
		}

		// Same key and build as the knowledge-base watcher (internal/kb):
		// canonical path, front matter, body chunks, origin=file.
		canonical, err := kbmeta.CanonicalPath(filepath.ToSlash(rel))
		if err != nil {
			log.Printf("  ✗ Invalid path: %v\n", err)
			continue
		}
		existing, err := store.GetKBDocument(ctx, canonical)
		if err != nil {
			log.Printf("  ✗ Failed to read the stored document: %v\n", err)
			continue
		}
		var metadata map[string]interface{}
		if existing != nil && len(existing.Metadata) > 0 {
			metadata = make(map[string]interface{}, len(existing.Metadata))
			for k, v := range existing.Metadata {
				if k != "front_matter_error" {
					metadata[k] = v
				}
			}
		}
		var legacy []string
		if base := strings.TrimSuffix(canonical, ".md"); base != canonical && base != "" {
			legacy = []string{base}
		}

		res, err := kbindex.Build(ctx, emb, raw, kbindex.Options{
			FilePath:     canonical,
			LegacyPaths:  legacy,
			Origin:       kbmeta.OriginFile,
			Metadata:     metadata,
			FileModTime:  fileInfo.ModTime(),
			ChunkSize:    1500,
			ChunkOverlap: 200,
		})
		if err != nil {
			log.Printf("  ✗ Failed to generate embeddings: %v\n", err)
			continue
		}
		if existing == nil && res.Write.Doc.DocCreatedAt.IsZero() {
			res.Write.Doc.DocCreatedAt = fileInfo.ModTime().UTC()
		}
		for _, warning := range res.Warnings {
			fmt.Printf("  ! %s\n", warning)
		}

		if _, err := store.SaveKBDocument(ctx, res.Write); err != nil {
			log.Printf("  ✗ Failed to save: %v\n", err)
			continue
		}

		fmt.Printf("  ✓ Saved %d chunks\n", len(res.Write.Chunks))
	}

	fmt.Println("\n✅ Reprocessing complete!")
}
