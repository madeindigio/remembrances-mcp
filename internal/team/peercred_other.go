//go:build !linux && !darwin && !windows

package team

import (
	"errors"
	"net"
)

// peerUID is not implemented on this platform, so every peer is refused:
// without a verified uid the socket would be open to anyone who can reach it.
func peerUID(*net.UnixConn) (uint32, error) {
	return 0, errors.New("peer credentials are not supported on this platform")
}
