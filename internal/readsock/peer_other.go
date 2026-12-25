//go:build !darwin && !linux

package readsock

import (
	"errors"
	"net"
)

// peerUID: with no way to ask who connected, nobody is admitted.
func peerUID(*net.UnixConn) (int, error) {
	return 0, errors.New("this system does not say who connected")
}
