//go:build !windows

package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// AdminSupported reports whether this platform serves the admin socket.
const AdminSupported = true

// adminTimeout bounds one admin connection, so a stuck client cannot pin a
// goroutine of the server.
const adminTimeout = 30 * time.Second

// adminMaxRequest bounds the size of a request.
const adminMaxRequest = 64 << 10

// Errors of the admin socket.
var (
	ErrAdminRunning = errors.New("another server already answers on the admin socket")
	ErrNoServer     = errors.New("no server answers on the admin socket")
)

// AdminServer serves the admin protocol on a unix socket.
type AdminServer struct {
	path     string
	service  *Service
	listener net.Listener
	logger   *slog.Logger
	selfUID  uint32

	mu        sync.Mutex
	closed    bool
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// ListenAdmin creates the admin socket at path.
//
// The socket is created under umask 0077 so it is never, even briefly,
// accessible to another user, and is then chmod 0600 for good measure. A
// socket file left behind by a crashed server is removed, but only after
// checking that nothing answers on it; a live server is never displaced.
func ListenAdmin(path string, svc *Service, logger *slog.Logger) (*AdminServer, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}

	old := syscall.Umask(0o077)
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, fmt.Errorf("team: listening on the admin socket %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("team: restricting the admin socket %s: %w", path, err)
	}
	return &AdminServer{
		path:     path,
		service:  svc,
		listener: l,
		logger:   logger,
		selfUID:  uint32(os.Getuid()),
	}, nil
}

// removeStaleSocket deletes a socket file nobody answers on. Anything that
// is not a socket is left alone and reported.
func removeStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("team: %s exists and is not a socket; refusing to replace it", path)
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		_ = c.Close()
		return fmt.Errorf("%w: %s", ErrAdminRunning, path)
	}
	return os.Remove(path)
}

// Path returns the socket path.
func (s *AdminServer) Path() string { return s.path }

// Serve accepts connections until Close. It returns nil after Close.
func (s *AdminServer) Serve() error {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return nil
		}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.handle(conn)
		}()
	}
}

// Close stops the server, waits for in-flight requests and removes the
// socket file.
// Close is idempotent.
func (s *AdminServer) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		err := s.listener.Close()
		s.wg.Wait()
		if rerr := os.Remove(s.path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) && err == nil {
			err = rerr
		}
		s.closeErr = err
	})
	return s.closeErr
}

func (s *AdminServer) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(adminTimeout))

	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return
	}
	uid, err := peerUID(uc)
	if err != nil {
		s.logger.Warn("Admin socket: could not read the peer credentials; closing", "error", err)
		return
	}
	if !peerAllowed(uid, s.selfUID) {
		s.logger.Warn("Admin socket: refusing a peer of another user", "peer_uid", uid, "server_uid", s.selfUID)
		return
	}

	var req AdminRequest
	if err := json.NewDecoder(io.LimitReader(conn, adminMaxRequest)).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(&AdminResponse{Error: "malformed admin request"})
		return
	}
	resp := Dispatch(context.Background(), s.service, req)
	// The response may carry a secret; only the operation and the outcome
	// are logged.
	s.logger.Info("Admin request", "op", req.Op, "peer_uid", uid, "ok", resp.Error == "")
	_ = json.NewEncoder(conn).Encode(resp)
}

// peerAllowed is the admin socket's whole authorisation rule: the peer must
// run as the server's own user, or as root.
func peerAllowed(peer, self uint32) bool {
	return peer == self || peer == 0
}

// SocketClient talks to a running server over the admin socket.
type SocketClient struct {
	Path string
}

// Do sends one request. It returns ErrNoServer when nothing answers, which
// is the CLI's cue to open the datastore itself.
func (c SocketClient) Do(ctx context.Context, req AdminRequest) (*AdminResponse, error) {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", c.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
			return nil, fmt.Errorf("%w (%s)", ErrNoServer, c.Path)
		}
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(adminTimeout))

	if err := json.NewEncoder(conn).Encode(&req); err != nil {
		return nil, err
	}
	var resp AdminResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the server closed the admin connection without answering (is the CLI running as the server's user?)")
		}
		return nil, err
	}
	return &resp, nil
}
