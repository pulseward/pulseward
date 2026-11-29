// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !darwin

package uptime

import (
	"errors"
	"net"
)

func listenICMP(bool) (net.PacketConn, error) {
	return nil, errors.New("ICMP ping is only supported on Linux and macOS")
}
