// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline
//
// Marker selection and CoT field mapping in this file are ported from
// Colorado-Mesh/meshcore-kotlin (MeshPicture, CotEvents), GPL-3.0-or-later.

package main

import (
	"fmt"
	"strings"
	"time"
)

// Cursor on Target events, ported from Colorado-Mesh/meshcore-kotlin CotEvents.kt.
//
// Every event is a bare <event> element with NO XML declaration. A TAK stream is a run
// of <event> elements; ATAK drops every event after the first if declarations appear.
const (
	unknownVal  = "9999999"
	pingType    = "t-x-c-t"
	pongType    = "t-x-c-t-r"
	markerStale = 10 * time.Minute
	pongStale   = 20 * time.Second
)

type MarkerSpec struct {
	UID         string
	CotType     string
	Callsign    string
	Lat, Lon    float64
	AltMeters   *float64
	Team        string
	Role        string
	IconsetPath string
	Remarks     string
	Endpoint    string
}

func cotTime(t time.Time) string {
	return t.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
}

func coord(v float64) string { return fmt.Sprintf("%.6f", v) }

func escapeXML(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;")
	return r.Replace(stripControl(s))
}

func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' {
			return -1
		}
		return r
	}, s)
}

func Marker(m MarkerSpec, now time.Time) string {
	t := cotTime(now)
	hae := unknownVal
	if m.AltMeters != nil {
		hae = fmt.Sprintf("%.1f", *m.AltMeters)
	}
	var d strings.Builder
	d.WriteString("<contact callsign=\"" + escapeXML(m.Callsign) + "\"")
	if m.Endpoint != "" {
		d.WriteString(" endpoint=\"" + escapeXML(m.Endpoint) + "\"")
	}
	d.WriteString("/>")
	if m.Team != "" || m.Role != "" {
		d.WriteString("<__group")
		if m.Team != "" {
			d.WriteString(" name=\"" + escapeXML(m.Team) + "\"")
		}
		if m.Role != "" {
			d.WriteString(" role=\"" + escapeXML(m.Role) + "\"")
		}
		d.WriteString("/>")
	}
	if m.IconsetPath != "" {
		d.WriteString("<usericon iconsetpath=\"" + escapeXML(m.IconsetPath) + "\"/>")
	}
	if m.Remarks != "" {
		d.WriteString("<remarks>" + escapeXML(m.Remarks) + "</remarks>")
	}
	return "<event version=\"2.0\" uid=\"" + escapeXML(m.UID) + "\" type=\"" + escapeXML(m.CotType) + "\"" +
		" time=\"" + t + "\" start=\"" + t + "\" stale=\"" + cotTime(now.Add(markerStale)) + "\" how=\"m-g\">" +
		"<point lat=\"" + coord(m.Lat) + "\" lon=\"" + coord(m.Lon) + "\"" +
		" hae=\"" + hae + "\" ce=\"" + unknownVal + "\" le=\"" + unknownVal + "\"/>" +
		"<detail>" + d.String() + "</detail>" +
		"</event>"
}

func Pong(now time.Time) string {
	t := cotTime(now)
	return "<event version=\"2.0\" uid=\"takPong\" type=\"" + pongType + "\"" +
		" time=\"" + t + "\" start=\"" + t + "\" stale=\"" + cotTime(now.Add(pongStale)) + "\" how=\"h-g-i-g-o\">" +
		"<point lat=\"0\" lon=\"0\" hae=\"0\" ce=\"" + unknownVal + "\" le=\"" + unknownVal + "\"/>" +
		"</event>"
}
