package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestContactIcons(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		contactType byte
		repeater    string
		room        string
		wantIcon    string
		wantType    string
	}{
		{"default repeater", advRepeater, defaultRepeaterIcon, defaultRoomIcon, defaultRepeaterIcon, cotInfra},
		{"default room", advRoom, defaultRepeaterIcon, defaultRoomIcon, defaultRoomIcon, cotInfra},
		{"custom repeater", advRepeater, "custom/group/icon.png", defaultRoomIcon, "custom/group/icon.png", cotInfra},
		{"custom room", advRoom, defaultRepeaterIcon, "custom/group/room.png", "custom/group/room.png", cotInfra},
		{"disabled repeater", advRepeater, "none", defaultRoomIcon, "", cotInfra},
		{"disabled room", advRoom, defaultRepeaterIcon, "none", "", cotInfra},
		{"companion unchanged", advCompanion, defaultRepeaterIcon, defaultRoomIcon, "", cotCompanion},
		{"sensor unchanged", advSensor, defaultRepeaterIcon, defaultRoomIcon, "", cotSensor},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Team: "Cyan", RepeaterIcon: iconPath(tt.repeater), RoomIcon: iconPath(tt.room)}
			contact := &Contact{PubKey: []byte{1}, Type: tt.contactType, Name: "node", Lat: 41, Lon: -87, LastAdvert: now}
			picture := NewPicture()
			picture.PutContact(contact)
			sweep := picture.Markers(cfg, now)
			if len(sweep) != 1 {
				t.Fatalf("got %d markers, want 1", len(sweep))
			}
			for name, marker := range map[string]MarkerSpec{"sweep": sweep[0], "update": markerFor(contact, cfg)} {
				if marker.CotType != tt.wantType || marker.IconsetPath != tt.wantIcon {
					t.Errorf("%s: type %q, icon %q; want %q, %q", name, marker.CotType, marker.IconsetPath, tt.wantType, tt.wantIcon)
				}
				xml := Marker(marker, now)
				proto := MarkerProto(marker, now)
				if tt.wantIcon == "" {
					if strings.Contains(xml, "<usericon") || bytes.Contains(proto, []byte("<usericon")) {
						t.Errorf("%s: unexpected usericon in output", name)
					}
				} else {
					detail := `<usericon iconsetpath="` + tt.wantIcon + `"/>`
					if !strings.Contains(xml, detail) || !bytes.Contains(proto, []byte(detail)) {
						t.Errorf("%s: expected icon detail in XML and protobuf", name)
					}
				}
			}
		})
	}
}
