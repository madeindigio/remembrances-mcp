//go:build windows

package team

import (
	"context"
	"errors"
	"log/slog"
)

// AdminSupported reports whether this platform serves the admin socket. On
// Windows the CLI works offline only; a named pipe is a follow-up.
const AdminSupported = false

// Errors of the admin socket.
var (
	ErrAdminRunning     = errors.New("another server already answers on the admin socket")
	ErrNoServer         = errors.New("no server answers on the admin socket")
	ErrAdminUnsupported = errors.New("the admin socket is not available on Windows; the team CLI works offline only")
)

// AdminServer is unavailable on Windows.
type AdminServer struct{}

// ListenAdmin always fails on Windows.
func ListenAdmin(string, *Service, *slog.Logger) (*AdminServer, error) {
	return nil, ErrAdminUnsupported
}

// Path returns "".
func (*AdminServer) Path() string { return "" }

// Serve returns ErrAdminUnsupported.
func (*AdminServer) Serve() error { return ErrAdminUnsupported }

// Close does nothing.
func (*AdminServer) Close() error { return nil }

// SocketClient never reaches a server on Windows.
type SocketClient struct {
	Path string
}

// Do returns ErrNoServer, sending the CLI to the offline path.
func (SocketClient) Do(context.Context, AdminRequest) (*AdminResponse, error) {
	return nil, ErrNoServer
}
