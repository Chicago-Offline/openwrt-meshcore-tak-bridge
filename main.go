// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"flag"
	"log"
	"time"
)

type Config struct {
	Team         string
	RepeaterIcon string
	RoomIcon     string
	MaxAge       time.Duration
	Refresh      time.Duration

	// Self marker. See Picture.SelfMarker for why "radio" is not the default.
	SelfMode     string
	SelfLat      float64
	SelfLon      float64
	SelfCallsign string
	SelfCot      string
}

// Self marker modes.
const (
	selfOff   = "off"
	selfFixed = "fixed"
	selfRadio = "radio"
)

// Companion protocol commands.
const (
	cmdAppStart      = 0x01
	cmdGetContacts   = 0x04
	cmdGetDeviceTime = 0x05
	cmdDeviceQuery   = 0x16
)

func appStart(name string) []byte {
	p := make([]byte, 0, 8+len(name))
	p = append(p, cmdAppStart, 0x01)
	p = append(p, 0, 0, 0, 0, 0, 0) // reserved[6]
	return append(p, []byte(name)...)
}

func main() {
	dev := flag.String("dev", "/dev/ttyACM0", "MeshCore companion serial device")
	listen := flag.String("listen", "0.0.0.0:8087", "TAK stream listen address")
	team := flag.String("team", "Cyan", "ATAK team colour for companion nodes")
	relayIcon := flag.String("repeater-icon", "", "iconset path for repeaters")
	roomIcon := flag.String("room-icon", "", "iconset path for room servers")
	maxAge := flag.Duration("max-age", 0, "hide nodes whose last advert is older than this (0 = no limit)")
	refresh := flag.Duration("refresh", 5*time.Minute, "marker refresh interval (stale is 10m)")
	poll := flag.Duration("poll", 60*time.Second, "contact list poll interval")
	appName := flag.String("app-name", "tak", "name reported to the radio")
	selfMode := flag.String("self", selfOff, "publish bridge's own marker: off | fixed | radio")
	selfLat := flag.Float64("self-lat", 0, "latitude for -self=fixed")
	selfLon := flag.Float64("self-lon", 0, "longitude for -self=fixed")
	selfCall := flag.String("self-callsign", "", "callsign for the bridge marker (default: radio name)")
	selfCot := flag.String("self-cot", cotInfra, "CoT type for the bridge marker")
	udpAddr := flag.String("udp", "", "also send CoT to this UDP address (\""+atakSAGroup+"\" is ATAK's default SA group; empty = off)")
	udpIface := flag.String("udp-iface", "", "interface to send multicast from, e.g. br-lan (required on a multi-interface router)")
	udpFormat := flag.String("udp-format", fmtProtobuf, "UDP wire format: protobuf | xml | both (ATAK 5.x mesh SA is protobuf)")
	udpTTL := flag.Int("udp-ttl", 1, "multicast TTL (1 = this link only)")
	udpInterval := flag.Duration("udp-interval", 60*time.Second, "UDP full-picture sweep interval (stale is 10m)")
	udpPace := flag.Duration("udp-pace", 5*time.Millisecond, "delay between UDP datagrams; wifi multicast drops bursts")
	flag.Parse()

	cfg := &Config{
		Team: *team, RepeaterIcon: *relayIcon, RoomIcon: *roomIcon,
		MaxAge: *maxAge, Refresh: *refresh,
		SelfMode: *selfMode, SelfLat: *selfLat, SelfLon: *selfLon,
		SelfCallsign: *selfCall, SelfCot: *selfCot,
	}

	switch cfg.SelfMode {
	case selfOff:
	case selfFixed:
		if !validPos(cfg.SelfLat, cfg.SelfLon) {
			log.Fatalf("-self=fixed needs a valid -self-lat/-self-lon (got %v,%v)", cfg.SelfLat, cfg.SelfLon)
		}
		log.Printf("self: fixed marker at %.6f,%.6f", cfg.SelfLat, cfg.SelfLon)
	case selfRadio:
		log.Printf("self: using radio-reported position -- WARNING: this is the last STORED advert, " +
			"not a live fix. An unlocked GPS will plot this router wherever the node last ran.")
	default:
		log.Fatalf("-self must be off, fixed or radio (got %q)", cfg.SelfMode)
	}

	s, err := OpenSerial(*dev)
	if err != nil {
		log.Fatalf("open %s: %v", *dev, err)
	}
	defer s.Close()
	log.Printf("radio: opened %s", *dev)

	pic := NewPicture()
	frames := make(chan []byte, 1024)
	errc := make(chan error, 1)
	go s.Frames(frames, errc)

	srv := NewTakServer(*listen, pic, cfg)
	if *listen != "" {
		go func() { log.Fatal(srv.Serve()) }()
	} else {
		log.Printf("tak: TCP listener disabled (-listen empty)")
	}

	switch *udpFormat {
	case fmtXML, fmtProtobuf, fmtBoth:
	default:
		log.Fatalf("-udp-format must be %s, %s or %s (got %q)", fmtProtobuf, fmtXML, fmtBoth, *udpFormat)
	}

	var udp *UdpSender
	if *udpAddr != "" {
		u, err := NewUdpSender(*udpAddr, *udpIface, *udpFormat, *udpTTL, *udpInterval, *udpPace)
		if err != nil {
			log.Fatalf("udp: %v", err)
		}
		defer u.Close()
		udp = u
		via := *udpIface
		if via == "" {
			via = "kernel default route -- set -udp-iface if markers do not arrive"
		}
		log.Printf("udp: sending %s to %s via %s, ttl %d, sweep every %s", *udpFormat, *udpAddr, via, *udpTTL, *udpInterval)
		go udp.Loop(func() []MarkerSpec { return pic.Markers(cfg, time.Now()) })
	}

	if err := s.Send(appStart(*appName)); err != nil {
		log.Fatalf("APP_START: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	s.Send([]byte{cmdDeviceQuery, 0x01})
	s.Send([]byte{cmdGetContacts})

	go func() {
		t := time.NewTicker(*poll)
		defer t.Stop()
		for range t.C {
			if err := s.Send([]byte{cmdGetContacts}); err != nil {
				log.Printf("radio: poll failed: %v", err)
			}
		}
	}()

	for {
		select {
		case err := <-errc:
			log.Fatalf("radio: read: %v", err)
		case p, ok := <-frames:
			if !ok {
				log.Fatal("radio: serial closed")
			}
			handleFrame(p, pic, srv, udp, cfg)
		}
	}
}

func handleFrame(p []byte, pic *Picture, srv *TakServer, udp *UdpSender, cfg *Config) {
	if len(p) == 0 {
		return
	}
	switch p[0] {
	case respSelfInfo:
		si, err := parseSelfInfo(p)
		if err != nil {
			log.Printf("self_info: %v", err)
			return
		}
		pic.SetSelf(si)
		log.Printf("radio: %q  %d.%03d MHz  bw %d  sf %d  cr %d  pos %.6f,%.6f",
			si.Name, si.FreqKHz/1000, si.FreqKHz%1000, si.BwHz/1000, si.SF, si.CR, si.Lat, si.Lon)
	case respContactsStart:
		if len(p) >= 5 {
			log.Printf("radio: contact list incoming, %d entries", le32(p[1:5]))
		}
	case respContact:
		c, err := parseContact(p)
		if err != nil {
			log.Printf("contact: %v", err)
			return
		}
		pic.PutContact(c)
		if c.HasPosition() {
			// Push the single changed marker immediately; do not wait for refresh.
			m := markerFor(c, cfg)
			srv.Broadcast(Marker(m, time.Now()))
			if udp != nil {
				udp.SendSpecs(m)
			}
		}
	}
}

func markerFor(c *Contact, cfg *Config) MarkerSpec {
	_, skewed := contactAge(c.LastAdvert, time.Now())
	m := MarkerSpec{UID: c.UID(), CotType: c.CotType(), Callsign: c.Name, Lat: c.Lat, Lon: c.Lon, Remarks: remarks(c, skewed)}
	if m.Callsign == "" {
		m.Callsign = c.UID()
	}
	switch c.Type {
	case advCompanion:
		m.Team, m.Role, m.Endpoint = cfg.Team, "Team Member", "*:-1:stcp"
	case advRepeater:
		m.IconsetPath = cfg.RepeaterIcon
	case advRoom:
		m.IconsetPath = cfg.RoomIcon
	}
	return m
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}
