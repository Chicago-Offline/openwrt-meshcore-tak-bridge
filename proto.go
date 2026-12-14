// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"encoding/binary"
	"math"
	"strings"
	"time"
)

// TAK Protocol Version 1 ("Mesh SA") encoder.
//
// WHY THIS FILE EXISTS
//
// ATAK's multicast SA port does NOT speak CoT XML any more. 5.x handsets emit and
// expect a protobuf payload behind a three byte magic header; an XML datagram on
// 239.2.3.1:6969 is silently discarded, with no error anywhere in the ATAK log.
// That is exactly what happened here: the UDP sweep was verified on the wire, on
// both radios, with zero loss, and ATAK still showed nothing.
//
// The schema below was recovered by capturing a real ATAK 5.8.0.10 self-SA
// datagram off the WLAN and decoding it field by field, so the field numbers and
// wire types are observed, not guessed:
//
//	wire     := 0xbf 0x01 0xbf || TakMessage
//	TakMessage { 1: TakControl takControl, 2: CotEvent cotEvent }
//	CotEvent   { 1:type 2:access 3:qos 4:opex 5:uid 6:sendTime 7:startTime
//	             8:staleTime 9:how 10:lat 11:lon 12:hae 13:ce 14:le 15:detail }
//	Detail     { 1:xmlDetail 2:contact 3:group 4:precisionLocation 5:status
//	             6:takv 7:track }
//	Contact    { 1:endpoint 2:callsign }
//	Group      { 1:name 2:role }
//
// Two details that cost real debugging time:
//
//   - The three time fields are uint64 varints in EPOCH MILLISECONDS, not the
//     ISO-8601 strings the XML uses. A seconds value parses fine and puts every
//     marker ~56 years in the past, i.e. permanently stale and invisible.
//
//   - lat/lon/hae/ce/le are fixed64 doubles (wire type 1), not varints and not
//     strings.
//
// There is no protobuf dependency on purpose. The message set is tiny, fixed, and
// write-only; pulling google.golang.org/protobuf plus generated code into an
// OpenWrt package to emit six fields is not a trade worth making.

// takProtoHeader marks a TAK Protocol v1 datagram.
var takProtoHeader = []byte{0xbf, 0x01, 0xbf}

// UDP output encodings.
const (
	fmtXML      = "xml"
	fmtProtobuf = "protobuf"
	fmtBoth     = "both"
)

// unknownF is the CoT "value not known" sentinel, as a float.
const unknownF = 9999999.0

// --- minimal protobuf writer ---------------------------------------------

type pbuf struct{ b []byte }

func (p *pbuf) varint(v uint64) {
	for v >= 0x80 {
		p.b = append(p.b, byte(v)|0x80)
		v >>= 7
	}
	p.b = append(p.b, byte(v))
}

func (p *pbuf) tag(field int, wire int) { p.varint(uint64(field)<<3 | uint64(wire)) }

// str writes a length-delimited field, skipping empty values. Protobuf treats an
// absent string and an empty string identically, so there is nothing to lose.
func (p *pbuf) str(field int, s string) {
	if s == "" {
		return
	}
	p.bytes(field, []byte(s))
}

func (p *pbuf) bytes(field int, v []byte) {
	p.tag(field, 2)
	p.varint(uint64(len(v)))
	p.b = append(p.b, v...)
}

func (p *pbuf) uint(field int, v uint64) {
	p.tag(field, 0)
	p.varint(v)
}

func (p *pbuf) double(field int, v float64) {
	p.tag(field, 1)
	var x [8]byte
	binary.LittleEndian.PutUint64(x[:], math.Float64bits(v))
	p.b = append(p.b, x[:]...)
}

// msg writes a nested message built by fn. Always emitted, even when empty: ATAK
// sends takControl as a zero length submessage and we match that.
func (p *pbuf) msg(field int, fn func(*pbuf)) {
	var in pbuf
	fn(&in)
	p.bytes(field, in.b)
}

// --- CoT -> TakMessage ----------------------------------------------------

// MarkerProto encodes one marker as a complete TAK Protocol v1 datagram.
func MarkerProto(m MarkerSpec, now time.Time) []byte {
	hae := unknownF
	if m.AltMeters != nil {
		hae = *m.AltMeters
	}

	var out pbuf
	out.b = append(out.b, takProtoHeader...)
	out.msg(1, func(c *pbuf) {}) // takControl, empty
	out.msg(2, func(e *pbuf) {
		e.str(1, m.CotType)
		e.str(2, "Undefined") // access
		e.str(5, m.UID)
		e.uint(6, millis(now))
		e.uint(7, millis(now))
		e.uint(8, millis(now.Add(markerStale)))
		e.str(9, "m-g")
		e.double(10, m.Lat)
		e.double(11, m.Lon)
		e.double(12, hae)
		e.double(13, unknownF) // ce
		e.double(14, unknownF) // le
		e.msg(15, func(d *pbuf) {
			// Anything without a typed field rides along as raw XML. ATAK merges
			// xmlDetail back into <detail> before handing the event to plugins,
			// so remarks and user icons work exactly as they do over TCP.
			d.str(1, xmlDetail(m))
			if m.Callsign != "" || m.Endpoint != "" {
				d.msg(2, func(c *pbuf) {
					c.str(1, m.Endpoint)
					c.str(2, m.Callsign)
				})
			}
			if m.Team != "" || m.Role != "" {
				d.msg(3, func(g *pbuf) {
					g.str(1, m.Team)
					g.str(2, m.Role)
				})
			}
		})
	})
	return out.b
}

// xmlDetail renders the detail children that have no typed protobuf field.
func xmlDetail(m MarkerSpec) string {
	var d strings.Builder
	if m.IconsetPath != "" {
		d.WriteString("<usericon iconsetpath=\"" + escapeXML(m.IconsetPath) + "\"/>")
	}
	if m.Remarks != "" {
		d.WriteString("<remarks>" + escapeXML(m.Remarks) + "</remarks>")
	}
	return d.String()
}

func millis(t time.Time) uint64 { return uint64(t.UnixNano() / int64(time.Millisecond)) }
