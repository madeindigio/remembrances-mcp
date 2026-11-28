//go:build surrealprobe

package main

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
	"github.com/surrealdb/surrealdb.go/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/connection"
	"github.com/surrealdb/surrealdb.go/v2/pkg/connection/gorillaws"
	sdkhttp "github.com/surrealdb/surrealdb.go/v2/pkg/connection/http"
)

// backend is the engine a probe statement runs against: the embedded library
// linked into this tree, or a remote server reached through the Go SDK. The
// probe asks one question of either, so both answer in the same shape.
type backend interface {
	// Query runs a statement (or a batch). It returns the rows of the last
	// statement, and an error when any statement of the batch failed.
	Query(stmt string, params map[string]interface{}) ([]interface{}, error)
	// Name identifies the engine in the report: "embedded" or the server
	// version string.
	Name() string
	Close()
}

type embeddedBackend struct{ db *surrealembedded.DB }

func openEmbedded(ctx context.Context, ns, database string) (backend, error) {
	db, err := surrealembedded.NewFromURL(ctx, "memory")
	if err != nil {
		return nil, fmt.Errorf("failed to open the embedded engine: %w", err)
	}
	if err := db.Use(ns, database); err != nil {
		return nil, fmt.Errorf("failed to select namespace and database: %w", err)
	}
	return &embeddedBackend{db: db}, nil
}

func (e *embeddedBackend) Query(stmt string, params map[string]interface{}) ([]interface{}, error) {
	return e.db.Query(stmt, params)
}
func (e *embeddedBackend) Name() string { return "embedded" }
func (e *embeddedBackend) Close()       { _ = e.db.Close() }

type remoteBackend struct {
	db      *surrealdb.DB
	version string
}

func openRemote(ctx context.Context, rawURL, user, pass, ns, database string) (backend, error) {
	u, err := url.ParseRequestURI(rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %q: %w", rawURL, err)
	}
	conf := connection.NewConfig(u)
	var con connection.Connection
	switch u.Scheme {
	case "ws", "wss":
		con = gorillaws.New(conf)
	case "http", "https":
		con = sdkhttp.New(conf)
	default:
		return nil, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	db, err := surrealdb.FromConnection(ctx, con)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", rawURL, err)
	}
	if user != "" {
		if _, err := db.SignIn(ctx, map[string]interface{}{"user": user, "pass": pass}); err != nil {
			return nil, fmt.Errorf("failed to sign in: %w", err)
		}
	}
	if err := db.Use(ctx, ns, database); err != nil {
		return nil, fmt.Errorf("failed to select namespace and database: %w", err)
	}
	r := &remoteBackend{db: db, version: "remote"}
	if v, err := db.Version(ctx); err == nil && v != nil {
		r.version = v.Version
	}
	return r, nil
}

func (r *remoteBackend) Query(stmt string, params map[string]interface{}) ([]interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := surrealdb.Query[interface{}](ctx, r.db, stmt, params)
	if err != nil {
		return nil, err
	}
	if res == nil || len(*res) == 0 {
		return []interface{}{}, nil
	}
	for _, qr := range *res {
		if qr.Error != nil {
			return nil, qr.Error
		}
		if qr.Status != "OK" {
			return nil, fmt.Errorf("statement status %s", qr.Status)
		}
	}
	last := (*res)[len(*res)-1].Result
	switch v := last.(type) {
	case nil:
		return []interface{}{}, nil
	case []interface{}:
		return v, nil
	default:
		return []interface{}{v}, nil
	}
}
func (r *remoteBackend) Name() string { return r.version }
func (r *remoteBackend) Close()       { _ = r.db.Close(context.Background()) }
