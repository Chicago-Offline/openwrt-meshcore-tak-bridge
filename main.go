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

// How often to retry a UDP sender that could not be created at startup.
const udpRetry = 30 * time.Second

const (
	defaultRepeaterIcon = "de450cbf-2ffc-47fb-bd2b-ba2db89b035e/Incident/Communication-Ops-Generic.png"
	defaultRoomIcon     = "34ae1613-9645-4222-a9d2-e5f243dea2865/Buildings/office.png"
)

func iconPath(path string) string {
	if path == "none" {
		return ""
	}
	return path
}

// Self marker modes.
const (
	selfOff   = "off"
	selfFixed = "fixed"
	selfRadio = "radio"
)

// Companion protocol commands.
//
// 🔴 SELF_INFO (resp 0x05) is the reply to APP_START, *not* to DEVICE_QUERY.
// MeshCore firmware, examples/companion_radio/MyMesh.cpp:
//
//	#define RESP_CODE_SELF_INFO    5   // reply to CMD_APP_START
//	#define RESP_CODE_DEVICE_INFO  13  // a reply to CMD_DEVICE_QUERY
//
// DEVICE_QUERY returns firmware version, build date and manufacturer, and
// carries no position at all. Re-reading the radio's position therefore means
// re-sending APP_START.
const (
	cmdAppStart      = 0x01
	cmdGetContacts   = 0x04
	cmdGetDeviceTime = 0x05
	cmdDeviceQuery   = 0x16
	cmdRunCliCommand = 0x42 // 66, v14+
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
	statusAddr := flag.String("status", "0.0.0.0:8088", "HTTP diagnostics listen address, /selfinfo and /healthz (empty = off)")
	team := flag.String("team", "Cyan", "ATAK team colour for companion nodes")
	relayIcon := flag.String("repeater-icon", defaultRepeaterIcon, "iconset path for repeaters (none disables)")
	roomIcon := flag.String("room-icon", defaultRoomIcon, "iconset path for room servers (none disables)")
	maxAge := flag.Duration("max-age", 0, "hide nodes whose last advert is older than this (0 = no limit)")
	refresh := flag.Duration("refresh", 5*time.Minute, "marker refresh interval (stale is 10m)")
	poll := flag.Duration("poll", 60*time.Second, "contact list poll interval")
	selfPoll := flag.Duration("self-poll", 0, "re-query SELF_INFO this often; samples the radio position over time so /selfinfo can tell a live GPS fix from a stored constant (0 = only at startup)")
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
	nmeaAddr := flag.String("nmea", "", "serve NMEA 0183 for gpsd on this address, e.g. 127.0.0.1:2948 (empty = off; NOT 2947, that is gpsd's own client port)")
	nmeaInterval := flag.Duration("nmea-interval", time.Second, "NMEA sentence interval")
	flag.Parse()

	cfg := &Config{
		Team: *team, RepeaterIcon: iconPath(*relayIcon), RoomIcon: iconPath(*roomIcon),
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

	if *statusAddr != "" {
		// APP_START is what makes the radio re-emit SELF_INFO; the reply lands on
		// the normal frame path and updates the Picture. DEVICE_QUERY does NOT --
		// it answers with DEVICE_INFO, which carries no position.
		//
		// ⚠ Firmware side effect: the APP_START handler clears _iter_started, which
		// aborts an in-flight contacts sweep. Keep this off the -poll cadence.
		refresh := func() error { return s.Send(appStart(*appName)) }
		runCli := func(cmd string) (string, error) {
			return cliBus.Run(s, cmd, 3*time.Second)
		}
		st := NewStatusServer(*statusAddr, pic, cfg, refresh, runCli)
		go func() {
			if err := st.Serve(); err != nil {
				log.Printf("status: %v", err)
			}
		}()
	}

	switch *udpFormat {
	case fmtXML, fmtProtobuf, fmtBoth:
	default:
		log.Fatalf("-udp-format must be %s, %s or %s (got %q)", fmtProtobuf, fmtXML, fmtBoth, *udpFormat)
	}

	// 🔴 A UDP dial failure must NOT be fatal.
	//
	// Learned on R2, 2026-12-14: the router was moved to a spot with no wired
	// uplink, so it lost its default route. Dialling 239.2.3.1 then failed with
	// "network is unreachable" and log.Fatalf killed the whole bridge -- TAK
	// listener, status server, radio link and all -- into a procd respawn loop,
	// even though every one of those was healthy and the serial radio was fine.
	// One unreachable multicast group should cost exactly one feature.
	var udp *UdpSender
	if *udpAddr != "" {
		via := *udpIface
		if via == "" {
			via = "kernel default route -- set -udp-iface if markers do not arrive"
		}
		dial := func() (*UdpSender, error) {
			return NewUdpSender(*udpAddr, *udpIface, *udpFormat, *udpTTL, *udpInterval, *udpPace)
		}
		u, err := dial()
		if err != nil {
			log.Printf("udp: %v -- CoT multicast disabled, retrying every %s. "+
				"A router with no default route needs a multicast route, e.g. "+
				"ip route add 224.0.0.0/4 dev <iface>", err, udpRetry)
			go func() {
				for range time.Tick(udpRetry) {
					u, err := dial()
					if err != nil {
						continue
					}
					log.Printf("udp: recovered, sending %s to %s via %s, ttl %d, sweep every %s",
						*udpFormat, *udpAddr, via, *udpTTL, *udpInterval)
					go u.Loop(func() []MarkerSpec { return pic.Markers(cfg, time.Now()) })
					return
				}
			}()
		} else {
			defer u.Close()
			udp = u
			log.Printf("udp: sending %s to %s via %s, ttl %d, sweep every %s", *udpFormat, *udpAddr, via, *udpTTL, *udpInterval)
			go udp.Loop(func() []MarkerSpec { return pic.Markers(cfg, time.Now()) })
		}
	}

	if *nmeaAddr != "" {
		nm := NewNmeaServer(*nmeaAddr, pic, func(cmd string) (string, error) {
			return cliBus.Run(s, cmd, 3*time.Second)
		}, *nmeaInterval)
		go func() {
			if err := nm.Serve(); err != nil {
				log.Printf("nmea: %v", err)
			}
		}()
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

	if *selfPoll > 0 {
		log.Printf("radio: sampling SELF_INFO every %s", *selfPoll)
		go func() {
			t := time.NewTicker(*selfPoll)
			defer t.Stop()
			for range t.C {
				// APP_START, not DEVICE_QUERY: only APP_START makes the radio
				// re-send SELF_INFO (the one frame carrying lat/lon).
				if err := s.Send(appStart(*appName)); err != nil {
					log.Printf("radio: self poll failed: %v", err)
				}
			}
		}()
	}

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
	case respCliReply:
		cliBus.Post(string(trimNul(p[1:])))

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
