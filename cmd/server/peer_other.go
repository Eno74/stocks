//go:build !linux

package main

import (
	"errors"
	"net"
)

// peerUID is unknown here: the socket lets nobody in.
func peerUID(net.Conn) (int, error) { return 0, errors.New("not on this system") }
