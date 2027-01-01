// Package indexer provides the main indexing service for code projects.
// This file contains the core Indexer struct and main indexing operations.
// Types are in indexer_types.go
// Embedding generation is in indexer_embeddings.go
// Progress tracking is in indexer_progress.go
// Chunking is in indexer_chunks.go
package indexer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/pathguard"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/embedder"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// Indexer is the main code indexing service
type Indexer struct {
	config   IndexerConfig
	storage  storage.FullStorage
	embedder embedder.Embedder
	parser   *treesitter.Parser
	walker   *treesitter.ASTWalker

	// For progress tracking
	mu       sync.RWMutex
	progress map[string]*IndexingProgress
}

// NewIndexer creates a new indexer instance
func NewIndexer(storage storage.FullStorage, emb embedder.Embedder, config IndexerConfig) *Indexer {
	walkerConfig := treesitter.WalkerConfig{
		IncludeSourceCode: config.StoreSourceCode,
		MaxSymbolSize:     config.MaxSourceCodeLength,
	}

	return &Indexer{
		config:  config,
		storage: storage,
		// Code text is embedded in full: a text the model cannot take in
		// one call is split and averaged, never cut.
		embedder: embedder.NewFullTextEmbedder(emb, 0),
		parser:   treesitter.NewParser(),
		walker:   treesitter.NewASTWalker(walkerConfig),
		progress: make(map[string]*IndexingProgress),
	}
}

// IndexProject indexes a code project
func (idx *Indexer) IndexProject(ctx context.Context, projectPath string, projectName string) (string, error) {
	// Before anything touches the path: for a tenant a root outside
	// code-tools-roots is refused without even a stat.
	if err := CheckCodeToolsRoot(ctx, projectPath); err != nil {
		return "", err
	}

	// Normalize path
	absPath, err := filepath.Abs(projectPath)
	if err != nil {
		return "", fmt.Errorf("invalid project path: %w", err)
	}

	// Check path exists
	info, err := os.Stat(absPath)
	if err != nil {
		return "", fmt.Errorf("cannot access project path: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project path is not a directory: %s", absPath)
	}

	// Generate project ID from path
	projectID := idx.generateProjectID(absPath)

	// Use directory name if no name provided
	if projectName == "" {
		projectName = filepath.Base(absPath)
	}

	// Initialize progress tracking
	idx.initProgress(projectID)

	// Create or update project record
	project := &treesitter.CodeProject{
		ProjectID:      projectID,
		Name:           projectName,
		RootPath:       absPath,
		LanguageStats:  make(map[treesitter.Language]int),
		IndexingStatus: treesitter.IndexingStatusInProgress,
	}

	if err := idx.storage.CreateCodeProject(ctx, project); err != nil {
		return "", fmt.Errorf("failed to create project: %w", err)
	}

	// Scan for files
	slog.Info("Scanning project", "path", absPath)
	scanResult, err := idx.config.Scanner.Scan(absPath)
	if err != nil {
		idx.setError(projectID, err)
		return projectID, fmt.Errorf("failed to scan project: %w", err)
	}

	slog.Info("Found files to index", "count", scanResult.TotalFiles)
	idx.updateProgress(projectID, func(p *IndexingProgress) {
		p.FilesTotal = scanResult.TotalFiles
	})

	// Process files
	if err := idx.processFiles(ctx, projectID, absPath, scanResult.Files); err != nil {
		idx.setError(projectID, err)
		idx.storage.UpdateProjectStatus(ctx, projectID, treesitter.IndexingStatusFailed)
		return projectID, fmt.Errorf("indexing failed: %w", err)
	}

	// Update project with final stats
	now := time.Now()
	project.LastIndexedAt = &now
	project.IndexingStatus = treesitter.IndexingStatusCompleted
	project.LanguageStats = scanResult.GetLanguageStats()

	if err := idx.storage.CreateCodeProject(ctx, project); err != nil {
		slog.Warn("failed to update project stats", "error", err)
	}

	// Explicitly update the project status to completed
	// This ensures the status is updated even if CreateCodeProject's upsert doesn't update it
	if err := idx.storage.UpdateProjectStatus(ctx, projectID, treesitter.IndexingStatusCompleted); err != nil {
		slog.Warn("failed to update project status to completed", "error", err)
	}

	idx.updateProgress(projectID, func(p *IndexingProgress) {
		p.Status = treesitter.IndexingStatusCompleted
	})

	slog.Info("Indexing completed for project", "name", projectName)
	return projectID, nil
}

// processFiles processes all discovered files
func (idx *Indexer) processFiles(ctx context.Context, projectID, rootPath string, files []ScannedFile) error {
	// Create work channel
	fileChan := make(chan ScannedFile, len(files))
	errChan := make(chan error, idx.config.Concurrency)
	var wg sync.WaitGroup

	// Start workers - each with its own parser to avoid tree-sitter thread-safety issues
	for i := 0; i < idx.config.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Create a parser per worker - tree-sitter parsers are NOT thread-safe
			workerParser := treesitter.NewParser()
			for file := range fileChan {
				// Recover from panics to prevent one file from crashing the entire process
				func() {
					defer func() {
						if r := recover(); r != nil {
							slog.Error("PANIC recovered while processing file",
								"file", file.RelPath,
								"panic", r)
							errChan <- fmt.Errorf("panic processing %s: %v", file.RelPath, r)
						}
					}()

					if err := idx.processFileWithParser(ctx, projectID, rootPath, file, workerParser); err != nil {
						slog.Warn("Error processing file, continuing with next",
							"file", file.RelPath,
							"error", err)
						errChan <- err
					}
				}()
			}
		}()
	}

	// Send files to workers
	for _, file := range files {
		select {
		case <-ctx.Done():
			close(fileChan)
			return ctx.Err()
		case fileChan <- file:
		}
	}
	close(fileChan)

	// Wait for workers to finish
	wg.Wait()
	close(errChan)

	// Collect errors
	var errors []error
	for err := range errChan {
		errors = append(errors, err)
	}

	// Log summary but don't fail unless ALL files failed
	totalFiles := len(files)
	failedFiles := len(errors)

	if failedFiles > 0 {
		successRate := float64(totalFiles-failedFiles) / float64(totalFiles) * 100
		slog.Warn("Some files failed during indexing",
			"failed_count", failedFiles,
			"total_count", totalFiles,
			"success_rate", fmt.Sprintf("%.1f%%", successRate))

		// Only return error if ALL files failed
		if failedFiles == totalFiles {
			return fmt.Errorf("all %d files failed during indexing", failedFiles)
		}

		// Partial success - log warning but continue
		slog.Info("Indexing completed with partial success",
			"successful_files", totalFiles-failedFiles,
			"failed_files", failedFiles)
	}

	return nil
}

// processFile processes a single source file using the shared parser (for single-threaded use)
func (idx *Indexer) processFile(ctx context.Context, projectID, rootPath string, file ScannedFile) error {
	return idx.processFileWithParser(ctx, projectID, rootPath, file, idx.parser)
}

// processFileWithParser processes a single source file with a specific parser instance
func (idx *Indexer) processFileWithParser(ctx context.Context, projectID, rootPath string, file ScannedFile, parser *treesitter.Parser) error {
	idx.updateProgress(projectID, func(p *IndexingProgress) {
		p.CurrentFile = file.RelPath
	})

	// Check if file has changed
	existingFile, err := idx.storage.GetCodeFile(ctx, projectID, file.RelPath)
	if err != nil {
		return fmt.Errorf("failed to check existing file: %w", err)
	}

	if existingFile != nil && existingFile.FileHash == file.Hash {
		// File hasn't changed, skip
		idx.updateProgress(projectID, func(p *IndexingProgress) {
			p.FilesIndexed++
		})
		return nil
	}

	// Read file content
	content, err := pathguard.ReadRegularFile(file.AbsPath)
	if err != nil {
		return fmt.Errorf("failed to read file: %w", err)
	}

	// Parse the bytes just read, with the provided parser instance. Parsing
	// by path would reopen the file, and the second open is past every
	// containment and file-type check made on the first.
	lang := file.Language
	tree, err := parser.Parse(ctx, content, lang)
	if err != nil {
		return fmt.Errorf("failed to parse file: %w", err)
	}

	// Extract symbols
	symbols, err := idx.walker.ExtractSymbols(tree, content, lang, file.RelPath, projectID)
	if err != nil {
		return fmt.Errorf("failed to extract symbols: %w", err)
	}

	// Delete old symbols for this file
	if existingFile != nil {
		if err := idx.storage.DeleteSymbolsByFile(ctx, projectID, file.RelPath); err != nil {
			slog.Warn("failed to delete old symbols", "error", err)
		}
	}

	// Generate embeddings for symbols (with error recovery)
	if err := idx.generateEmbeddings(ctx, symbols); err != nil {
		slog.Warn("Failed to generate embeddings for some/all symbols, saving without embeddings",
			"file", file.RelPath,
			"error", err,
			"symbol_count", len(symbols))
		// Continue without embeddings - symbols will be saved without embedding vectors
	}

	// Save symbols
	if err := idx.storage.SaveCodeSymbols(ctx, symbols); err != nil {
		return fmt.Errorf("failed to save symbols: %w", err)
	}

	// Save file record
	codeFile := &treesitter.CodeFile{
		ProjectID:    projectID,
		FilePath:     file.RelPath,
		Language:     file.Language,
		FileHash:     file.Hash,
		SymbolsCount: len(symbols),
		IndexedAt:    time.Now(),
	}

	if err := idx.storage.SaveCodeFile(ctx, codeFile); err != nil {
		return fmt.Errorf("failed to save file record: %w", err)
	}

	// Process large symbols for chunking (with error recovery)
	if err := idx.processLargeSymbols(ctx, projectID, file.RelPath, symbols); err != nil {
		slog.Warn("Failed to process large symbols for chunking, skipping chunk generation",
			"file", file.RelPath,
			"error", err)
		// Continue even if chunking fails - main symbols are already saved
	}

	idx.updateProgress(projectID, func(p *IndexingProgress) {
		p.FilesIndexed++
		p.SymbolsFound += len(symbols)
	})

	return nil
}

// generateProjectID creates a stable project ID from the path
func (idx *Indexer) generateProjectID(absPath string) string {
	// Use sanitized path as ID
	id := strings.ReplaceAll(absPath, "/", "_")
	id = strings.ReplaceAll(id, "\\", "_")
	id = strings.ReplaceAll(id, ":", "_")
	id = strings.TrimPrefix(id, "_")

	// Limit length
	if len(id) > 100 {
		id = id[len(id)-100:]
	}

	return id
}

// ErrFileNotFound is ReindexFile's one answer for a file it cannot reach.
var ErrFileNotFound = errors.New("file not found")

func fileNotFound(stage string, cause error) error {
	if cause != nil {
		slog.Debug("reindex refused", "stage", stage, "error_type", fmt.Sprintf("%T", cause))
	} else {
		slog.Debug("reindex refused", "stage", stage)
	}
	return ErrFileNotFound
}

// ReindexFile re-indexes a single file
func (idx *Indexer) ReindexFile(ctx context.Context, projectID, filePath string) error {
	// Get project to find root path
	project, err := idx.storage.GetCodeProject(ctx, projectID)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}
	if project == nil {
		return fmt.Errorf("project not found: %s", projectID)
	}
	if !project.Writable {
		return storage.ErrReadOnlyScope
	}
	if err := CheckCodeToolsRoot(ctx, project.RootPath); err != nil {
		return err
	}

	// The path is caller-supplied (code_reindex_file) or comes from the
	// watcher; either way it must stay inside the project root, and a
	// symlink may only be followed to a target inside it.
	//
	// Every way of failing to reach the file (outside the root, through an
	// escaping symlink, missing, not a regular file, unreadable) answers the
	// same ErrFileNotFound: the path is the caller's, and telling those
	// cases apart would let it probe the server's filesystem. The cause is
	// logged at debug only, by type.
	//
	// The extension is checked first, on the requested name, and an
	// unsupported one gets the same answer: otherwise an existing non-code
	// file and a missing one would be told apart.
	lang, ok := treesitter.GetLanguageByExtension(strings.TrimPrefix(filepath.Ext(filePath), "."))
	if !ok {
		return fileNotFound("extension", nil)
	}

	absPath, err := pathguard.ReadPath(project.RootPath, filePath)
	if err != nil {
		return fileNotFound("resolve", err)
	}

	// Check file exists and is a regular file
	info, err := os.Stat(absPath)
	if err != nil {
		return fileNotFound("stat", err)
	}
	if !info.Mode().IsRegular() {
		return fileNotFound("type", pathguard.ErrNotRegular)
	}

	// Calculate hash
	hash, err := idx.config.Scanner.calculateHash(absPath)
	if err != nil {
		return fileNotFound("hash", err)
	}

	file := ScannedFile{
		AbsPath:  absPath,
		RelPath:  filePath,
		Language: lang,
		Size:     info.Size(),
		Hash:     hash,
	}

	return idx.processFile(ctx, projectID, project.RootPath, file)
}

// GetScanner returns the file scanner used by this indexer.
func (idx *Indexer) GetScanner() *FileScanner {
	return idx.config.Scanner
}

// DeleteProject removes a project and all its data
func (idx *Indexer) DeleteProject(ctx context.Context, projectID string) error {
	return idx.storage.DeleteCodeProject(ctx, projectID)
}
