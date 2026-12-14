// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// StatusServer is a small read-only HTTP diagnostic surface.
//
// It is deliberately NOT on the TAK port. -listen (8087) is a raw CoT byte
// stream with no framing of its own; ATAK reads bare <event> elements straight
// off the socket. Serving HTTP there would inject status lines into the CoT
// stream and break every connected client, so this gets its own listener.
type StatusServer struct {
	addr string
	pic  *Picture
	cfg  *Config

	// refresh asks the radio for a fresh SELF_INFO. The reply arrives
	// asynchronously on the serial frame channel, so handlers that use this
	// must wait briefly before reading the Picture back.
	refresh func() error

	// cli runs a MeshCore device CLI command and returns its reply text.
	cli func(cmd string) (string, error)
}

func NewStatusServer(addr string, pic *Picture, cfg *Config, refresh func() error, cli func(string) (string, error)) *StatusServer {
	return &StatusServer{addr: addr, pic: pic, cfg: cfg, refresh: refresh, cli: cli}
}

// selfInfoReport is the /selfinfo JSON body.
type selfInfoReport struct {
	Observed bool   `json:"observed"`
	Name     string `json:"name,omitempty"`

	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
	// Wire values, undivided. Two reads with identical raw ints are the same
	// stored constant; a live GPS jitters in the low digits.
	LatRaw int32 `json:"lat_raw_microdeg"`
	LonRaw int32 `json:"lon_raw_microdeg"`

	FreqKHz uint32 `json:"freq_khz,omitempty"`
	BwHz    uint32 `json:"bw_hz,omitempty"`
	SF      byte   `json:"sf,omitempty"`
	CR      byte   `json:"cr,omitempty"`

	Observations    int    `json:"observations"`
	PositionChanges int    `json:"position_changes"`
	FirstSeen       string `json:"first_seen,omitempty"`
	LastSeen        string `json:"last_seen,omitempty"`
	LastChange      string `json:"last_position_change,omitempty"`
	ObservedWindow  string `json:"observed_window,omitempty"`

	ServerTime string `json:"server_time"`
	SelfMode   string `json:"self_mode"`
	Verdict    string `json:"verdict"`
}

// verdict turns the observation counters into a plain answer about whether this
// radio is actually supplying GPS, which is the only thing that decides whether
// an NMEA/gpsd feed is worth building.
func verdict(obs, changes int) string {
	switch {
	case obs == 0:
		return "no SELF_INFO seen yet"
	case obs == 1:
		return "only 1 observation -- poll again before concluding anything"
	case changes == 0:
		return "STATIC: position identical across all observations -- this is a stored advert constant, not a live GPS fix. Do not feed it to gpsd; use -self=fixed with surveyed coordinates."
	default:
		return "MOVING: position changed -- a live GPS fix is plausible, an NMEA feed to gpsd would carry real data."
	}
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (s *StatusServer) handleSelfInfo(w http.ResponseWriter, r *http.Request) {
	// ?refresh=1 asks the radio for a current SELF_INFO rather than reporting the
	// cached one. That means APP_START -- the only command the firmware answers
	// with SELF_INFO -- handled on the normal frame path, so we poke it and give
	// the radio a moment to answer.
	if r.URL.Query().Get("refresh") != "" && s.refresh != nil {
		if err := s.refresh(); err != nil {
			log.Printf("status: self refresh: %v", err)
		} else {
			time.Sleep(500 * time.Millisecond)
		}
	}

	obs, changes, first, last, lastChange := s.pic.SelfStats()
	rep := selfInfoReport{
		Observations:    obs,
		PositionChanges: changes,
		FirstSeen:       rfc3339(first),
		LastSeen:        rfc3339(last),
		LastChange:      rfc3339(lastChange),
		ServerTime:      rfc3339(time.Now()),
		SelfMode:        s.cfg.SelfMode,
		Verdict:         verdict(obs, changes),
	}
	if !first.IsZero() && !last.IsZero() {
		rep.ObservedWindow = last.Sub(first).Round(time.Second).String()
	}
	if si := s.pic.Self(); si != nil {
		rep.Observed = true
		rep.Name = si.Name
		rep.Lat, rep.Lon = si.Lat, si.Lon
		rep.LatRaw, rep.LonRaw = si.LatRaw, si.LonRaw
		rep.FreqKHz, rep.BwHz, rep.SF, rep.CR = si.FreqKHz, si.BwHz, si.SF, si.CR
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(&rep)
}

func (s *StatusServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"ok":       true,
		"contacts": s.pic.Count(),
		"time":     rfc3339(time.Now()),
	})
}

func (s *StatusServer) Serve() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/selfinfo", s.handleSelfInfo)
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/gps", s.handleGps)
	mux.HandleFunc("/cli", s.handleCli)

	srv := &http.Server{
		Addr:              s.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("status: listening on %s (/selfinfo, /gps, /cli, /healthz)", s.addr)
	return srv.ListenAndServe()
}

// trimNul cuts a C string at its first NUL and trims surrounding whitespace.
// Firmware CLI replies are NUL-terminated inside a fixed buffer.
func trimNul(b []byte) []byte {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return bytes.TrimSpace(b)
}

// cliBroker carries RESP_CODE_CLI_REPLY frames from the serial reader goroutine
// back to whichever HTTP handler asked for them.
//
// The companion protocol has no request IDs: a CLI reply is just the next 0x1d
// frame to arrive. So a single in-flight command at a time, under a mutex, is
// the only correct model. Anything concurrent would hand one caller another
// caller's answer.
type cliBroker struct {
	mu   sync.Mutex // serialises callers: one outstanding CLI command at a time
	ch   chan string
	chMu sync.Mutex
}

var cliBus = &cliBroker{}

// Post is called from the frame dispatcher. It never blocks: if nobody is
// waiting, an unsolicited CLI reply is simply dropped.
func (b *cliBroker) Post(reply string) {
	b.chMu.Lock()
	ch := b.ch
	b.chMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- reply:
	default:
	}
}

// Run sends a device CLI command and waits for its reply.
func (b *cliBroker) Run(s *Serial, cmd string, timeout time.Duration) (string, error) {
	cmd = strings.TrimSpace(cmd)
	if len(cmd) < 2 {
		// Firmware requires len >= 3 for the whole frame (opcode + 2 chars).
		return "", fmt.Errorf("cli: command too short")
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	ch := make(chan string, 1)
	b.chMu.Lock()
	b.ch = ch
	b.chMu.Unlock()
	defer func() {
		b.chMu.Lock()
		b.ch = nil
		b.chMu.Unlock()
	}()

	frame := append([]byte{cmdRunCliCommand}, []byte(cmd)...)
	if err := s.Send(frame); err != nil {
		return "", err
	}
	select {
	case r := <-ch:
		return r, nil
	case <-time.After(timeout):
		return "", fmt.Errorf("cli: timeout after %s waiting for reply", timeout)
	}
}

// gpsReport answers the only question that matters before building an NMEA feed:
// does this radio have a GPS receiver with an actual fix?
//
// The device CLI 'gps' verb reports "on, active, fix, 9 sats" / "off" /
// "Can't find GPS" straight from the LocationProvider, which is far more
// trustworthy than inferring liveness from whether SELF_INFO lat/lon moved --
// SELF_INFO's position is sensors.node_lat, which is restored from flash prefs
// at boot and only overwritten by GPS when the firmware was built with
// ENV_INCLUDE_GPS and has a valid fix.
type gpsReport struct {
	Raw     string `json:"raw"`
	Present bool   `json:"receiver_present"`
	Enabled bool   `json:"enabled"` // EN pin on
	Active  bool   `json:"active"`  // not deactivated in settings
	Sats    int    `json:"satellites"`
	// FixAge is how long ago the receiver last produced a position, as the
	// firmware reports it ("3 sats 48s ago"). Empty when not reported.
	FixAge string `json:"last_fix_age,omitempty"`
	Mode   string `json:"mode,omitempty"` // e.g. "continuous"
	// Fix is tri-state: only set when the firmware says so in words.
	// Older builds print "fix"/"no fix"; 1.19 prints sats + age instead.
	Fix *bool `json:"fix,omitempty"`

	ServerTime string `json:"server_time"`
	Verdict    string `json:"verdict"`
}

// Two firmware generations print different things for the bare 'gps' verb:
//
//	older : "on, active, fix, 9 sats"  /  "off"  /  "Can't find GPS"
//	1.19  : "> on, active, 3 sats 48s ago, continuous"
//
// Parse defensively and never invent a fix the firmware did not claim.
var (
	gpsSatsRe = regexp.MustCompile(`(\d+)\s*sats?`)
	gpsAgeRe  = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?\s*(?:ms|s|m|h|d))\s+ago`)
)

func parseGpsReply(raw string) gpsReport {
	g := gpsReport{Raw: raw, ServerTime: rfc3339(time.Now())}
	low := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), ">")))

	switch {
	case strings.Contains(low, "can't find gps"), strings.Contains(low, "not found"),
		strings.Contains(low, "unknown command"):
		g.Verdict = "NO GPS: this build has no location provider, so SELF_INFO lat/lon is the stored prefs constant. Use -self=fixed with surveyed coordinates; do not build a gpsd feed."
		return g
	case low == "off":
		g.Present = true
		g.Verdict = "GPS present but powered off (EN pin low). No live position."
		return g
	}

	g.Present = true
	g.Enabled = strings.HasPrefix(low, "on")
	g.Active = strings.Contains(low, "active") && !strings.Contains(low, "deactivated")
	if m := gpsSatsRe.FindStringSubmatch(low); m != nil {
		g.Sats, _ = strconv.Atoi(m[1])
	}
	if m := gpsAgeRe.FindStringSubmatch(low); m != nil {
		g.FixAge = strings.ReplaceAll(m[1], " ", "")
	}
	if strings.Contains(low, "continuous") {
		g.Mode = "continuous"
	} else if strings.Contains(low, "duty") {
		g.Mode = "duty-cycled"
	}
	if strings.Contains(low, "no fix") {
		f := false
		g.Fix = &f
	} else if strings.Contains(low, "fix") {
		f := true
		g.Fix = &f
	}

	switch {
	case !g.Enabled:
		g.Verdict = "GPS receiver reports not enabled. Position is not being updated."
	case !g.Active:
		g.Verdict = "GPS deactivated in device settings. Position is not being updated."
	case g.Fix != nil && !*g.Fix:
		g.Verdict = "NO FIX: receiver is on but has not acquired. SELF_INFO lat/lon is still the last stored position."
	case g.FixAge != "" && g.Sats > 0:
		g.Verdict = "RECEIVER LIVE: " + strconv.Itoa(g.Sats) + " sats, last position " + g.FixAge +
			" ago. This firmware does not print a fix flag, so confirm with /selfinfo position_changes over several minutes before trusting it. " +
			"Note <4 sats cannot give a 3D fix. Even with a fix, SELF_INFO carries no HDOP, altitude, speed, course or UTC, and any NMEA timestamp must come from system time, never the radio clock."
	default:
		g.Verdict = "GPS on, but the reply carried no satellite or age detail: " + raw
	}
	return g
}

func (s *StatusServer) handleGps(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	if s.cli == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		enc.Encode(map[string]any{"error": "CLI passthrough not available"})
		return
	}
	raw, err := s.cli("gps")
	if err != nil {
		w.WriteHeader(http.StatusGatewayTimeout)
		enc.Encode(map[string]any{"error": err.Error()})
		return
	}
	rep := parseGpsReply(raw)
	enc.Encode(&rep)
}

// handleCli is a raw device CLI passthrough: /cli?cmd=ver
//
// 🔴 This can change device settings (the firmware CLI has 'set' verbs that
// call savePrefs()). It is a diagnostic hole, not a UI. The listener is bound
// to the LAN and gated by the router firewall; do not expose it to WAN.
func (s *StatusServer) handleCli(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	if s.cli == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		enc.Encode(map[string]any{"error": "CLI passthrough not available"})
		return
	}
	cmd := r.URL.Query().Get("cmd")
	if cmd == "" {
		w.WriteHeader(http.StatusBadRequest)
		enc.Encode(map[string]any{"error": "missing ?cmd="})
		return
	}
	raw, err := s.cli(cmd)
	if err != nil {
		w.WriteHeader(http.StatusGatewayTimeout)
		enc.Encode(map[string]any{"error": err.Error(), "cmd": cmd})
		return
	}
	enc.Encode(map[string]any{"cmd": cmd, "reply": raw})
}
