// Package storage is the public name of the core storage contract.
//
// # Why this package exists
//
// The storage interfaces live in internal/storage, which the Go tool forbids
// any other module from importing. That is the right home for the
// implementation, and it was the wrong home for the contract: a module such as
// Alchemai Mem implements modules.StorageWrapperProvider, whose method is
//
//	WrapStorage(primary storage.FullStorage) storage.FullStorage
//
// and a type that cannot be named cannot be embedded, so the forwarding shim a
// wrapper needs cannot be written outside the core. Type inference gets a
// module as far as declaring the method, but not as far as returning a
// different value from it, because Go forbids embedding a type parameter in a
// struct. The consequence was that a wrapper module could install nothing and
// enforcement rested entirely on the RM-2 and RM-3 predicates.
//
// A type alias is not a new type: `pkg/storage.FullStorage` and
// `internal/storage.FullStorage` are the same type, so a value of one is a
// value of the other, a method declared with one satisfies an interface
// declared with the other, and an embedded field of one promotes the methods
// of the other. That is all an external wrapper needs.
//
// # Rules for this package
//
// It is a pure alias layer. It declares no interface, no struct and no
// function body of its own, so there is exactly one definition of every name
// and the two spellings cannot drift. Anything that needs logic belongs in
// internal/storage and is re-exported here, never re-implemented.
//
// See ADR 004 in the Alchemai suite knowledge base.
package storage

import "github.com/madeindigio/remembrances-mcp/v2/internal/storage"

// The storage contracts. A module names these to write a wrapper; the core
// keeps implementing the same types under their internal name.
type (
	// Storage is the three-layer memory contract: facts, vectors, graph,
	// documents and events.
	Storage = storage.Storage

	// StatsProvider reports counts and sizes for a principal.
	StatsProvider = storage.StatsProvider

	// CodeStorage is the code indexing contract.
	CodeStorage = storage.CodeStorage

	// StorageWithStats is Storage plus StatsProvider, the shape the MCP tool
	// manager takes.
	StorageWithStats = storage.StorageWithStats

	// FullStorage is the shape modules.ModuleConfig carries and
	// modules.StorageWrapperProvider wraps.
	FullStorage = storage.FullStorage

	// ChangeLister is the pull half of the sync contract (RM-9). It is a
	// standalone interface consumers assert for, not a member of FullStorage.
	ChangeLister = storage.ChangeLister

	// CodeSymbolLookup is the scoped symbol lookup of the code tools. Like
	// ChangeLister it is standalone, and consumers assert for it.
	CodeSymbolLookup = storage.CodeSymbolLookup

	// RecentActivityLister lists recent entities and documents for
	// last_to_remember. Standalone, asserted for.
	RecentActivityLister = storage.RecentActivityLister

	// KBDocumentStore is the document-level knowledge base (schema v17):
	// metadata, tags, wiki links and filtered search. Standalone, asserted
	// for.
	KBDocumentStore = storage.KBDocumentStore
)

// The named types the contract's signatures use. A wrapper that only forwards
// does not need them, but a wrapper that mediates a method has to spell its
// results, so they are re-exported with the interfaces rather than after the
// first module discovers one is missing.
type (
	// VectorResult is one hit of a vector similarity search.
	VectorResult = storage.VectorResult

	// Entity is a graph node.
	Entity = storage.Entity

	// Relationship is a graph edge.
	Relationship = storage.Relationship

	// GraphResult is one step of a graph traversal.
	GraphResult = storage.GraphResult

	// Document is a knowledge base document.
	Document = storage.Document

	// DocumentResult is one hit of a document search.
	DocumentResult = storage.DocumentResult

	// HybridSearchResult combines vector, graph and key-value hits.
	HybridSearchResult = storage.HybridSearchResult

	// MemoryStats is what StatsProvider returns.
	MemoryStats = storage.MemoryStats

	// ConnectionConfig configures a storage implementation.
	ConnectionConfig = storage.ConnectionConfig

	// Event is a stored temporal event.
	Event = storage.Event

	// EventSearchParams are the arguments of an event search.
	EventSearchParams = storage.EventSearchParams

	// EventSearchResult is one hit of an event search.
	EventSearchResult = storage.EventSearchResult

	// Change is one entry of the change feed; a tombstone carries Deleted.
	Change = storage.Change

	// CodeProject is an indexed project.
	CodeProject = storage.CodeProject

	// CodeFile is an indexed file.
	CodeFile = storage.CodeFile

	// CodeSymbol is an indexed symbol.
	CodeSymbol = storage.CodeSymbol

	// CodeSymbolSearchResult is one hit of a symbol similarity search.
	CodeSymbolSearchResult = storage.CodeSymbolSearchResult

	// CodeSymbolQuery is the argument of CodeSymbolLookup.FindCodeSymbols.
	CodeSymbolQuery = storage.CodeSymbolQuery

	// CodeIndexingJob is one indexing job record.
	CodeIndexingJob = storage.CodeIndexingJob

	// CodeChunk is one chunk of a large symbol.
	CodeChunk = storage.CodeChunk

	// CodeChunkSearchResult is one hit of a chunk similarity search.
	CodeChunkSearchResult = storage.CodeChunkSearchResult

	// KBDoc is one knowledge-base document (kb_doc).
	KBDoc = storage.KBDoc

	// KBLink is a stored, unresolved wiki link.
	KBLink = storage.KBLink

	// KBDocWrite is the argument of KBDocumentStore.SaveKBDocument.
	KBDocWrite = storage.KBDocWrite

	// KBSearchQuery are the options of KBDocumentStore.SearchKBDocuments.
	KBSearchQuery = storage.KBSearchQuery

	// KBSearchHit is one result of KBDocumentStore.SearchKBDocuments.
	KBSearchHit = storage.KBSearchHit

	// KBListQuery are the options of KBDocumentStore.ListKBDocuments.
	KBListQuery = storage.KBListQuery

	// KBMetadataPatch is a partial metadata update.
	KBMetadataPatch = storage.KBMetadataPatch

	// KBLinkView is a link resolved against the visible documents.
	KBLinkView = storage.KBLinkView

	// KBBacklink is a document linking to a given document.
	KBBacklink = storage.KBBacklink

	// KBRelated is a scored neighbour of a document.
	KBRelated = storage.KBRelated

	// KBWanted is an unresolved link target.
	KBWanted = storage.KBWanted
)

// The tenancy switch and its error, re-exported as values rather than wrapped
// in functions so this package keeps having no logic of its own. A commercial
// module that installs a real principal resolver turns the fail-closed switch
// on through SetRequirePrincipal; without this it could not reach it (RM-10).
var (
	// SetRequirePrincipal turns the legacy no-principal path on or off for
	// every storage implementation in the process.
	SetRequirePrincipal = storage.SetRequirePrincipal

	// SetExactSearchMaxRows sets how many rows a caller may read for a
	// vector search to compare all of them instead of using the index.
	SetExactSearchMaxRows = storage.SetExactSearchMaxRows

	// VectorSearchPlan tells whether a vector search over that many readable
	// rows compares them all, and how deep the index searches otherwise.
	VectorSearchPlan = storage.VectorSearchPlan

	// RequirePrincipal reports whether the legacy no-principal path is
	// disabled.
	RequirePrincipal = storage.RequirePrincipal

	// ErrNoPrincipal is the fail-closed error: no principal, deny.
	ErrNoPrincipal = storage.ErrNoPrincipal

	// ErrReadOnlyScope refuses a change to something the caller can only read.
	ErrReadOnlyScope = storage.ErrReadOnlyScope

	// SetEmbeddingDimension sets the vector dimension the schema is built
	// for. A module that provides its own embedder has to be able to declare
	// the dimension it produces.
	SetEmbeddingDimension = storage.SetEmbeddingDimension

	// EmbeddingDimension reports the vector dimension in force.
	EmbeddingDimension = storage.EmbeddingDimension

	// SetServicePrincipalProvider installs the principal the core's own
	// background work (the knowledge-base watcher, the code indexing jobs,
	// the code file watcher) runs as. A module that turns
	// SetRequirePrincipal on is expected to install one, or that work keeps
	// running as the legacy org's service identity.
	SetServicePrincipalProvider = storage.SetServicePrincipalProvider

	// ServicePrincipal returns the principal background work runs as.
	ServicePrincipal = storage.ServicePrincipal

	// ServiceContext installs the service principal in a context that has
	// none, and leaves a context that already carries one untouched.
	ServiceContext = storage.ServiceContext

	// BackgroundContext derives the context of work that outlives the call
	// that started it: cancellation dropped, principal kept.
	BackgroundContext = storage.BackgroundContext
)

// ServicePrincipalProvider returns the principal the core's background work
// runs as. A commercial module implements it to mint a real service principal
// of the org that owns the process.
type ServicePrincipalProvider = storage.ServicePrincipalProvider

// Write companions: statements a module commits in the transaction of a typed
// write. The contract is documented in internal/storage/write_companion.go.
type (
	// WriteCompanion is a set of statements to commit with one typed write.
	WriteCompanion = storage.WriteCompanion

	// WrittenRow identifies a row the write stored or invalidated.
	WrittenRow = storage.WrittenRow
)

// WrittenVar is the variable a companion reads the written rows from: an
// array of { id, version }.
const WrittenVar = storage.WrittenVar

var (
	// NewWriteCompanion returns a companion that runs statements with params.
	NewWriteCompanion = storage.NewWriteCompanion

	// WithWriteCompanion returns a context whose next typed write commits the
	// companion.
	WithWriteCompanion = storage.WithWriteCompanion

	// WriteCompanionFromContext returns the companion a context carries.
	WriteCompanionFromContext = storage.WriteCompanionFromContext

	// ErrCompanionUsed reports a companion that already served a write.
	ErrCompanionUsed = storage.ErrCompanionUsed

	// ErrCompanionNotCommitted reports a transaction that was cancelled.
	ErrCompanionNotCommitted = storage.ErrCompanionNotCommitted

	// ErrCompanionReturns reports a companion refused for using RETURN.
	ErrCompanionReturns = storage.ErrCompanionReturns
)

// NewSurrealDBStorage returns the storage the server itself uses, not yet
// connected: call Connect and then InitializeSchema. It lets a module kept
// outside this repository test its storage wrapper against the real one.
var NewSurrealDBStorage = storage.NewSurrealDBStorage
