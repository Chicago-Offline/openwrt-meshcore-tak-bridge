// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"fmt"
	"log"
	"net"
	"syscall"
	"time"
)

// UDP multicast output.
//
// ATAK listens on the SA multicast group 239.2.3.1:6969 out of the box, so this
// path needs NO configuration on the handset: no server entry, no certificates,
// no "TAK Server" at all. Join the router's WLAN and markers appear.
//
// Three things matter here and none of them are obvious:
//
//  1. ONE EVENT PER DATAGRAM. ATAK parses a datagram as a single CoT event. The
//     TCP path can stream <event> back to back; here, concatenating them means
//     everything after the first is discarded.
//
//  2. EGRESS INTERFACE IS NOT AUTOMATIC. A router has several interfaces and the
//     default multicast route is whatever the kernel picked, often the WAN. The
//     socket must be pinned with IP_MULTICAST_IF or the markers go out the wrong
//     side of the box and the WLAN never sees them.
//
//  3. WIFI MULTICAST IS UNRELIABLE AND SLOW. It is unacknowledged and sent at the
//     lowest basic rate. Writing 313 datagrams back to back will drop a large
//     share of them, so sweeps are paced.
const (
	atakSAGroup = "239.2.3.1:6969"

	// Conservative: stay inside a 1500 byte MTU with room for IP+UDP headers.
	maxDatagram = 1400
)

type UdpSender struct {
	conn     *net.UDPConn
	addr     *net.UDPAddr
	format   string
	interval time.Duration
	pace     time.Duration
}

// NewUdpSender dials the group and pins the egress interface.
func NewUdpSender(addr, ifname, format string, ttl int, interval, pace time.Duration) (*UdpSender, error) {
	ua, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", addr, err)
	}
	if ua.IP == nil || ua.IP.To4() == nil {
		return nil, fmt.Errorf("%s is not an IPv4 address", addr)
	}

	c, err := net.DialUDP("udp4", nil, ua)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}

	if ua.IP.IsMulticast() {
		if err := configureMulticast(c, ifname, ttl); err != nil {
			c.Close()
			return nil, err
		}
	} else {
		// Unicast is allowed on purpose: handy for pointing at one tablet, or at
		// a TAK server's UDP input, without changing anything else.
		log.Printf("udp: %s is not a multicast group, sending unicast", ua.IP)
	}

	return &UdpSender{conn: c, addr: ua, format: format, interval: interval, pace: pace}, nil
}

func configureMulticast(c *net.UDPConn, ifname string, ttl int) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}

	var ip4 [4]byte
	if ifname != "" {
		ifi, err := net.InterfaceByName(ifname)
		if err != nil {
			return fmt.Errorf("interface %q: %w", ifname, err)
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			return fmt.Errorf("interface %q addrs: %w", ifname, err)
		}
		found := false
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := n.IP.To4(); v4 != nil {
				copy(ip4[:], v4)
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("interface %q has no IPv4 address", ifname)
		}
	}

	var serr error
	cerr := rc.Control(func(fd uintptr) {
		if ifname != "" {
			if err := syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, ip4); err != nil {
				serr = fmt.Errorf("IP_MULTICAST_IF %s: %w", ifname, err)
				return
			}
		}
		if err := syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, ttl); err != nil {
			serr = fmt.Errorf("IP_MULTICAST_TTL %d: %w", ttl, err)
			return
		}
		// Loop stays on so a tcpdump or listener on the router itself can verify
		// output without a second device. It costs nothing off-box.
		if err := syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1); err != nil {
			serr = fmt.Errorf("IP_MULTICAST_LOOP: %w", err)
			return
		}
	})
	if cerr != nil {
		return cerr
	}
	return serr
}

// encode renders one marker in the configured wire format(s). "both" exists for
// mixed fleets: a legacy XML-only client and a modern protobuf client can share
// one group, at the cost of two datagrams per marker.
func (u *UdpSender) encode(m MarkerSpec, now time.Time) [][]byte {
	switch u.format {
	case fmtXML:
		return [][]byte{[]byte(Marker(m, now))}
	case fmtBoth:
		return [][]byte{MarkerProto(m, now), []byte(Marker(m, now))}
	default:
		return [][]byte{MarkerProto(m, now)}
	}
}

// SendSpecs encodes and writes markers, one event per datagram, paced.
func (u *UdpSender) SendSpecs(ms ...MarkerSpec) int {
	now := time.Now()
	n := 0
	for _, m := range ms {
		for _, dg := range u.encode(m, now) {
			if u.write(dg) {
				n++
			}
		}
	}
	return n
}

func (u *UdpSender) write(dg []byte) bool {
	if len(dg) > maxDatagram {
		log.Printf("udp: skipping %d byte event, over %d byte datagram limit", len(dg), maxDatagram)
		return false
	}
	u.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := u.conn.Write(dg); err != nil {
		log.Printf("udp: write: %v", err)
		return false
	}
	if u.pace > 0 {
		time.Sleep(u.pace)
	}
	return true
}

// Loop re-sends the whole picture on an interval.
//
// UDP has no connections, so there is no "client connected" moment at which to
// send a backlog: a handset that joins the WLAN mid-sweep simply waits for the
// next one. Keep the interval well inside the 10 minute CoT stale window.
func (u *UdpSender) Loop(dump func() []MarkerSpec) {
	t := time.NewTicker(u.interval)
	defer t.Stop()
	for range t.C {
		ms := dump()
		if len(ms) == 0 {
			continue
		}
		start := time.Now()
		n := u.SendSpecs(ms...)
		log.Printf("udp: swept %d markers (%d %s datagrams) to %s in %s",
			len(ms), n, u.format, u.addr, time.Since(start).Round(time.Millisecond))
	}
}

func (u *UdpSender) Close() error { return u.conn.Close() }
