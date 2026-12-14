// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline
//
// Marker selection and CoT field mapping in this file are ported from
// Colorado-Mesh/meshcore-kotlin (MeshPicture, CotEvents), GPL-3.0-or-later.

package main

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Companion protocol response codes observed on the wire.
const (
	respSelfInfo      = 0x05
	respContact       = 0x03
	respContactsStart = 0x02
	respDeviceInfo    = 0x0d
	respCurrTime      = 0x09
	respCliReply      = 0x1d // v14+, reply to CMD_RUN_CLI_COMMAND
)

// MeshCore advert types.
const (
	advNone      = 0
	advCompanion = 1 // ADV_TYPE_CHAT
	advRepeater  = 2
	advRoom      = 3
	advSensor    = 4
)

// CoT type atoms, matching Colorado-Mesh/meshcore-kotlin MeshPicture.
const (
	cotCompanion = "a-f-G-U-C" // a person carrying a radio
	cotSensor    = "a-f-G-E-S" // emplaced sensor
	cotInfra     = "a-f-G-I"   // installation: repeater, room server, unknown
)

type Contact struct {
	PubKey     []byte
	Type       byte
	Flags      byte
	OutPathLen int8
	Name       string
	LastAdvert time.Time
	Lat        float64
	Lon        float64
	LastMod    time.Time
}

// HasPosition mirrors the bridge's rule: a node without a reported position is a
// contact, not a marker. 0,0 is MeshCore's "unset", not the Gulf of Guinea.
func (c *Contact) HasPosition() bool { return c.Lat != 0 || c.Lon != 0 }

// UID is stable across restarts and renames: the node's public key is its identity.
// Truncated to 16 hex chars, as the bridge does.
func (c *Contact) UID() string {
	h := hex.EncodeToString(c.PubKey)
	if len(h) > 16 {
		h = h[:16]
	}
	return "MESHCORE-" + h
}

func (c *Contact) Kind() string {
	switch c.Type {
	case advCompanion:
		return "companion"
	case advRepeater:
		return "repeater"
	case advRoom:
		return "room server"
	case advSensor:
		return "sensor"
	}
	return "node"
}

// CotType follows the bridge's mapping: only a companion is a person; a sensor is a
// sensor; everything else is fixed infrastructure.
func (c *Contact) CotType() string {
	switch c.Type {
	case advCompanion:
		return cotCompanion
	case advSensor:
		return cotSensor
	}
	return cotInfra
}

// parseContact decodes a 148-byte RESP_CODE_CONTACT payload.
//
//	[0]       code 0x03
//	[1..33]   pubkey[32]
//	[33]      type        [34] flags        [35] out_path_len (int8)
//	[36..100] out_path[64]
//	[100..132] adv_name[32]
//	[132..136] last_advert u32   [136..140] adv_lat i32   [140..144] adv_lon i32
//	[144..148] lastmod u32
func parseContact(p []byte) (*Contact, error) {
	if len(p) < 148 {
		return nil, fmt.Errorf("contact frame too short: %d", len(p))
	}
	key := make([]byte, 32)
	copy(key, p[1:33])
	name := strings.TrimRight(string(p[100:132]), "\x00")
	name = strings.TrimSpace(name)
	return &Contact{
		PubKey:     key,
		Type:       p[33],
		Flags:      p[34],
		OutPathLen: int8(p[35]),
		Name:       name,
		LastAdvert: epoch(binary.LittleEndian.Uint32(p[132:136])),
		Lat:        float64(int32(binary.LittleEndian.Uint32(p[136:140]))) / 1e6,
		Lon:        float64(int32(binary.LittleEndian.Uint32(p[140:144]))) / 1e6,
		LastMod:    epoch(binary.LittleEndian.Uint32(p[144:148])),
	}, nil
}

type SelfInfo struct {
	AdvType  byte
	TxPower  byte
	PubKey   []byte
	Lat, Lon float64
	FreqKHz  uint32
	BwHz     uint32
	SF, CR   byte
	Name     string

	// Raw micro-degree integers exactly as they came off the wire. Float
	// comparison is fine here (the conversion is deterministic), but keeping the
	// ints makes "did this value change at all" unambiguous for the liveness
	// check in SetSelf, and lets /selfinfo report the wire value verbatim.
	LatRaw, LonRaw int32
}

// parseSelfInfo decodes RESP_CODE_SELF_INFO (73 bytes on fw v1.19.0), verified on wire.
func parseSelfInfo(p []byte) (*SelfInfo, error) {
	if len(p) < 58 {
		return nil, fmt.Errorf("self_info too short: %d", len(p))
	}
	key := make([]byte, 32)
	copy(key, p[4:36])
	return &SelfInfo{
		AdvType: p[1],
		TxPower: p[2],
		PubKey:  key,
		Lat:     float64(int32(binary.LittleEndian.Uint32(p[36:40]))) / 1e6,
		Lon:     float64(int32(binary.LittleEndian.Uint32(p[40:44]))) / 1e6,
		LatRaw:  int32(binary.LittleEndian.Uint32(p[36:40])),
		LonRaw:  int32(binary.LittleEndian.Uint32(p[40:44])),
		FreqKHz: binary.LittleEndian.Uint32(p[48:52]),
		BwHz:    binary.LittleEndian.Uint32(p[52:56]),
		SF:      p[56],
		CR:      p[57],
		Name:    strings.TrimRight(string(p[58:]), "\x00"),
	}, nil
}

func epoch(v uint32) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(int64(v), 0).UTC()
}

// Picture is the current view of the mesh.
type Picture struct {
	mu       sync.RWMutex
	contacts map[string]*Contact
	self     *SelfInfo

	// SELF_INFO liveness tracking. The position in SELF_INFO is the node's last
	// STORED advert, which on a GPS-less or unlocked node never changes. Counting
	// observations against position changes is the only way to tell a live fix
	// from a frozen constant without trusting the radio's own claims.
	selfObs        int
	selfChanges    int
	selfFirstSeen  time.Time
	selfLastSeen   time.Time
	selfLastChange time.Time
}

func NewPicture() *Picture { return &Picture{contacts: map[string]*Contact{}} }

func (p *Picture) PutContact(c *Contact) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.contacts[c.UID()] = c
}

func (p *Picture) SetSelf(s *SelfInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now().UTC()
	if p.selfObs == 0 {
		p.selfFirstSeen = now
	} else if p.self != nil && (p.self.LatRaw != s.LatRaw || p.self.LonRaw != s.LonRaw) {
		p.selfChanges++
		p.selfLastChange = now
	}
	p.selfObs++
	p.selfLastSeen = now
	p.self = s
}

// SelfStats reports how many SELF_INFO frames have been seen and how often the
// position actually moved. Zero changes over many observations means the radio is
// republishing a stored constant, not reporting a GPS fix.
func (p *Picture) SelfStats() (obs, changes int, first, last, lastChange time.Time) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.selfObs, p.selfChanges, p.selfFirstSeen, p.selfLastSeen, p.selfLastChange
}

func (p *Picture) Self() *SelfInfo {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.self
}

func (p *Picture) Count() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.contacts)
}

// Markers returns one MarkerSpec per node that has a position and is not older than
// maxAge (zero means no age limit).
func (p *Picture) Markers(cfg *Config, now time.Time) []MarkerSpec {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]MarkerSpec, 0, len(p.contacts))
	for _, c := range p.contacts {
		if !c.HasPosition() {
			continue
		}
		if !validPos(c.Lat, c.Lon) {
			continue
		}
		age, skewed := contactAge(c.LastAdvert, now)
		if cfg.MaxAge > 0 && !c.LastAdvert.IsZero() && age > cfg.MaxAge {
			continue
		}
		m := MarkerSpec{
			UID:      c.UID(),
			CotType:  c.CotType(),
			Callsign: c.Name,
			Lat:      c.Lat,
			Lon:      c.Lon,
			Remarks:  remarks(c, skewed),
		}
		if m.Callsign == "" {
			m.Callsign = c.UID()
		}
		switch c.Type {
		case advCompanion:
			// Only a companion is messageable; the endpoint makes ATAK treat it as a contact.
			m.Team = cfg.Team
			m.Role = "Team Member"
			m.Endpoint = "*:-1:stcp"
		case advRepeater:
			m.IconsetPath = cfg.RepeaterIcon
		case advRoom:
			m.IconsetPath = cfg.RoomIcon
		}
		out = append(out, m)
	}
	if sm, ok := p.selfMarkerLocked(cfg); ok {
		out = append(out, sm)
	}
	return out
}

// skewTolerance absorbs ordinary jitter between this bridge's clock and a node's.
// Anything further ahead than this is a node whose RTC was never set.
const skewTolerance = 60 * time.Second

// contactAge reports how long ago a contact last adverted, clamped at zero, and
// whether its timestamp is implausibly in the future.
//
// 🔴 LastAdvert comes from the SENDER's clock, so a node with an unset RTC adverts
// a timestamp in the future. now.Sub(future) is NEGATIVE, and a negative duration
// is never greater than a positive maxAge -- so an unclamped age filter silently
// keeps exactly the contacts most likely to be junk, no matter how low maxAge is
// set. Observed on the Chicago mesh 2026-12-14: six nodes adverting up to four
// days ahead, completely immune to max_age=72h.
//
// Clamping to zero fails OPEN: a node whose clock is wrong is still a node the
// radio demonstrably heard, and dropping it would hide real mesh members over a
// cosmetic defect. The tradeoff is that a genuinely stale contact with a broken
// clock cannot be aged out, so skewed contacts are flagged in remarks instead of
// being hidden -- the operator can see which positions carry no usable timestamp.
func contactAge(last, now time.Time) (age time.Duration, skewed bool) {
	if last.IsZero() {
		return 0, false
	}
	d := now.Sub(last)
	if d < -skewTolerance {
		return 0, true
	}
	if d < 0 {
		return 0, false
	}
	return d, false
}

// validPos rejects both out-of-range junk and MeshCore's 0,0 "unset" sentinel.
func validPos(lat, lon float64) bool {
	if lat == 0 && lon == 0 {
		return false
	}
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
}

// selfMarkerLocked builds the bridge's own marker. Caller holds p.mu.
//
// 🔴 Why "radio" is opt-in and never the default: the position in SELF_INFO is the
// node's last STORED advert position, not a live fix. Verified on this hardware
// 2026-12-13 -- three SELF_INFO reads 13 s apart were byte-identical at
// 37.710002,-121.924680 (Dublin, CA) while the radio was physically in Illinois,
// because its GPS had not acquired since being plugged in. Publishing that
// unconditionally plants the router 2900 km from where it is. A router is a fixed
// install, so "fixed" with surveyed coordinates is the right answer for most sites.
func (p *Picture) selfMarkerLocked(cfg *Config) (MarkerSpec, bool) {
	var lat, lon float64
	switch cfg.SelfMode {
	case selfFixed:
		lat, lon = cfg.SelfLat, cfg.SelfLon
	case selfRadio:
		if p.self == nil {
			return MarkerSpec{}, false
		}
		lat, lon = p.self.Lat, p.self.Lon
	default:
		return MarkerSpec{}, false
	}
	if !validPos(lat, lon) {
		return MarkerSpec{}, false
	}

	uid, call := "MESHCORE-BRIDGE", cfg.SelfCallsign
	if p.self != nil {
		if h := hex.EncodeToString(p.self.PubKey); len(h) >= 16 {
			uid = "MESHCORE-" + h[:16]
		}
		if call == "" {
			call = p.self.Name
		}
	}
	if call == "" {
		call = "MeshCore Bridge"
	}

	cot := cfg.SelfCot
	if cot == "" {
		cot = cotInfra
	}
	rem := "MeshCore TAK bridge"
	if p.self != nil {
		rem += fmt.Sprintf(", %d.%03d MHz sf%d cr%d, %d contacts",
			p.self.FreqKHz/1000, p.self.FreqKHz%1000, p.self.SF, p.self.CR, len(p.contacts))
	}
	if cfg.SelfMode == selfRadio {
		rem += " (position from radio advert, may be stale)"
	}
	return MarkerSpec{UID: uid, CotType: cot, Callsign: call, Lat: lat, Lon: lon, Remarks: rem}, true
}

func remarks(c *Contact, skewed bool) string {
	var b strings.Builder
	b.WriteString("MeshCore ")
	b.WriteString(c.Kind())
	if !c.LastAdvert.IsZero() {
		b.WriteString(", last advert ")
		b.WriteString(c.LastAdvert.Format("2006-01-02 15:04"))
		b.WriteString(" UTC")
	}
	if skewed {
		b.WriteString(" (clock skew: node RTC unset, age unknown)")
	}
	if c.OutPathLen >= 0 {
		b.WriteString(fmt.Sprintf(", %d hop", c.OutPathLen))
		if c.OutPathLen != 1 {
			b.WriteString("s")
		}
	} else {
		b.WriteString(", flood route")
	}
	return b.String()
}
