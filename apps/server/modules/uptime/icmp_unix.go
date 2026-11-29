// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux || darwin

package uptime

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

// listenICMP opens an unprivileged ICMP ("ping") socket: SOCK_DGRAM with IPPROTO_ICMP(V6).
func listenICMP(v6 bool) (net.PacketConn, error) {
	family, proto := syscall.AF_INET, syscall.IPPROTO_ICMP
	if v6 {
		family, proto = syscall.AF_INET6, syscall.IPPROTO_ICMPV6
	}
	fd, err := syscall.Socket(family, syscall.SOCK_DGRAM, proto)
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EPROTONOSUPPORT) {
		return nil, errors.New("ICMP is not permitted for the server process: allow unprivileged ping with sysctl net.ipv4.ping_group_range=\"0 2147483647\" (Docker sets this by default) or grant CAP_NET_RAW")
	}
	if err != nil {
		return nil, fmt.Errorf("ICMP socket: %w", err)
	}
	f := os.NewFile(uintptr(fd), "icmp")
	defer f.Close()
	return net.FilePacketConn(f)
}
