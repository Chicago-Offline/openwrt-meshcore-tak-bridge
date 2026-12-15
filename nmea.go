// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"bufio"
	"fmt"
	"log"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NMEA 0183 output, for gpsd.
//
// The MeshCore companion protocol has no NMEA in it at all. SELF_INFO carries
// two micro-degree integers and nothing else: no UTC, no altitude, no speed, no
// course, no HDOP, no satellite count, no fix flag. Everything gpsd normally
// reads from a receiver has to be either synthesised here or honestly left
// empty. This file does the latter wherever it cannot tell the truth.
//
// Point gpsd at it as a TCP source:
//
//	gpsd -N -n tcp://127.0.0.1:2948
//
// Deliberately NOT port 2947: that is gpsd's own client port. This is a feed
// INTO gpsd, not a gpsd replacement, and colliding with 2947 is the fastest way
// to produce a confusing half-working setup.
//
// 🔴 The validity flag is the whole point of this file.
//
// A MeshCore node with no GPS, or with a cold receiver, still reports a lat/lon:
// the constant stored in its preferences, which may be from another continent.
// Feeding that to gpsd as a valid fix would let it propagate into chrony, into
// ATAK self-position, into anything downstream, with no way to tell it from a
// real one. So a sentence is only marked valid when the radio's own GPS status
// says the receiver is live AND has enough satellites AND produced a position
// recently. Otherwise the position is still transmitted (useful for a human
// watching raw NMEA) but flagged void, and gpsd will correctly refuse to call
// it a fix.
const (
	// A 3D fix needs four satellites. Three can give a 2D fix only if the
	// receiver is told its altitude, which ours is not.
	nmeaMinSats = 4

	// How recent the radio's "last position" must be to count as live. The
	// firmware prints this as "3 sats 2m ago".
	nmeaMaxFixAge = 90 * time.Second

	// GPS status is a CLI round trip over the same serial link the contacts
	// sweep uses. Poll it on its own slow cadence, never per sentence.
	nmeaGpsPoll = 30 * time.Second
)

type NmeaServer struct {
	addr     string
	pic      *Picture
	cli      func(string) (string, error)
	interval time.Duration

	mu   sync.RWMutex
	gps  gpsReport
	seen bool
}

func NewNmeaServer(addr string, pic *Picture, cli func(string) (string, error), interval time.Duration) *NmeaServer {
	return &NmeaServer{addr: addr, pic: pic, cli: cli, interval: interval}
}

// pollGps keeps a cached view of the radio's GPS status.
func (n *NmeaServer) pollGps() {
	refresh := func() {
		if n.cli == nil {
			return
		}
		raw, err := n.cli("gps")
		if err != nil {
			log.Printf("nmea: gps status: %v", err)
			return
		}
		g := parseGpsReply(raw)
		n.mu.Lock()
		n.gps, n.seen = g, true
		n.mu.Unlock()
	}
	refresh()
	t := time.NewTicker(nmeaGpsPoll)
	defer t.Stop()
	for range t.C {
		refresh()
	}
}

// live reports whether the radio's GPS is currently believable, and why not.
func (n *NmeaServer) live() (bool, string) {
	n.mu.RLock()
	g, seen := n.gps, n.seen
	n.mu.RUnlock()

	if !seen {
		return false, "GPS status not yet read from radio"
	}
	if !g.Present {
		return false, "no GPS receiver on this node"
	}
	if !g.Enabled {
		return false, "GPS receiver not enabled"
	}
	if !g.Active {
		return false, "GPS deactivated in device settings"
	}
	if g.Fix != nil && !*g.Fix {
		return false, "receiver reports no fix"
	}
	if g.Sats < nmeaMinSats {
		return false, fmt.Sprintf("%d satellites, need %d for a 3D fix", g.Sats, nmeaMinSats)
	}
	age, ok := parseFixAge(g.FixAge)
	if !ok {
		return false, "receiver did not report how old the position is"
	}
	if age > nmeaMaxFixAge {
		return false, fmt.Sprintf("last position %s ago, older than %s", g.FixAge, nmeaMaxFixAge)
	}
	return true, ""
}

// parseFixAge reads the firmware's compact age format: "0s", "48s", "2m", "1h".
func parseFixAge(s string) (time.Duration, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, false
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	// Bare number means seconds.
	if v, err := strconv.Atoi(s); err == nil {
		return time.Duration(v) * time.Second, true
	}
	return 0, false
}

// sentences renders the current position as NMEA.
//
// Returns nil when there is no position at all; a node that has never reported
// one should produce silence, not a sentence full of zeroes at null island.
func (n *NmeaServer) sentences(now time.Time) []string {
	si := n.pic.Self()
	if si == nil || !validPos(si.Lat, si.Lon) {
		return nil
	}

	n.mu.RLock()
	sats := n.gps.Sats
	n.mu.RUnlock()

	ok, _ := n.live()
	utc := now.UTC()
	hhmmss := utc.Format("150405.00")
	ddmmyy := utc.Format("020106")

	lat, ns := degToNmea(si.Lat, 2)
	lon, ew := degToNmea(si.Lon, 3)
	if ns == "" {
		ns = "N"
	}
	if ew == "" {
		ew = "E"
	}

	status, mode, quality := "V", "N", "0"
	if ok {
		status, mode, quality = "A", "A", "1"
	}

	// Empty fields are intentional and are valid NMEA: speed, course, magnetic
	// variation, HDOP, altitude and geoid separation are all unknown to us.
	// Inventing zeroes would make gpsd report a stationary sea-level fix.
	rmc := fmt.Sprintf("GPRMC,%s,%s,%s,%s,%s,%s,,,%s,,,%s",
		hhmmss, status, lat, ns, lon, ew, ddmmyy, mode)
	gga := fmt.Sprintf("GPGGA,%s,%s,%s,%s,%s,%s,%02d,,,M,,M,,",
		hhmmss, lat, ns, lon, ew, quality, sats)

	return []string{nmeaLine(rmc), nmeaLine(gga)}
}

// nmeaLine adds the "$" prefix, the XOR checksum and CRLF.
func nmeaLine(body string) string {
	var cs byte
	for i := 0; i < len(body); i++ {
		cs ^= body[i]
	}
	return fmt.Sprintf("$%s*%02X\r\n", body, cs)
}

// degToNmea converts signed decimal degrees to NMEA ddmm.mmmm plus hemisphere.
func degToNmea(deg float64, intDigits int) (string, string) {
	hemi := "N"
	if intDigits == 3 {
		hemi = "E"
	}
	if deg < 0 {
		if intDigits == 3 {
			hemi = "W"
		} else {
			hemi = "S"
		}
		deg = -deg
	}
	d := math.Floor(deg)
	m := (deg - d) * 60
	return fmt.Sprintf("%0*d%07.4f", intDigits, int(d), m), hemi
}

func (n *NmeaServer) Serve() error {
	ln, err := net.Listen("tcp", n.addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", n.addr, err)
	}
	go n.pollGps()
	log.Printf("nmea: listening on %s, a sentence pair every %s; point gpsd at tcp://%s",
		n.addr, n.interval, n.addr)

	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go n.serveClient(c)
	}
}

func (n *NmeaServer) serveClient(c net.Conn) {
	defer c.Close()
	peer := c.RemoteAddr()
	log.Printf("nmea: %s connected", peer)
	defer func() { log.Printf("nmea: %s disconnected", peer) }()

	// gpsd never sends anything to an NMEA source, but a reader keeps the
	// connection honest: without it a half-closed client is only noticed on the
	// next write, which may be a whole interval away.
	go func() {
		br := bufio.NewReader(c)
		for {
			if _, err := br.ReadByte(); err != nil {
				return
			}
		}
	}()

	var lastWarn string
	t := time.NewTicker(n.interval)
	defer t.Stop()
	for {
		ss := n.sentences(time.Now())
		if len(ss) == 0 {
			// No position yet. Stay quiet rather than emit null island.
			if lastWarn != "nopos" {
				log.Printf("nmea: no radio position yet, sending nothing")
				lastWarn = "nopos"
			}
		} else {
			if ok, why := n.live(); !ok && lastWarn != why {
				log.Printf("nmea: sending VOID sentences: %s", why)
				lastWarn = why
			} else if ok && lastWarn != "live" {
				log.Printf("nmea: position is live, sending valid sentences")
				lastWarn = "live"
			}
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			for _, s := range ss {
				if _, err := c.Write([]byte(s)); err != nil {
					log.Printf("nmea: %s write: %v", peer, err)
					return
				}
			}
		}
		<-t.C
	}
}
