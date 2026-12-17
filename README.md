# openwrt-meshcore-tak-bridge

Serves Cursor on Target to ATAK/WinTAK clients from a MeshCore companion radio
attached to an OpenWrt router over USB serial.

One radio feeds every client on the WLAN. This is the router model, not the
Android-loopback model the reference implementation uses.

> **Not the same project as [Colorado-Mesh/meshcore-tak-bridge](https://github.com/Colorado-Mesh/meshcore-tak-bridge).**
> But, very much inspired by it.  That one is an Android app in Kotlin: it runs on the phone next to ATAK, holds
> its own radio, and serves CoT over `127.0.0.1` to that one device.
> This is a Go daemon on the router — no JVM, a 2.3 MB static aarch64 binary, and
> one radio covering every ATAK client on the WLAN instead of one radio per person.
> The marker mapping is ported from theirs so the two agree on the map.

The installed binary, procd service and UCI config stay `meshcore-tak-bridge`:
the `openwrt-` prefix names the project and is redundant once you are on the router.

Marker mapping is ported from `Colorado-Mesh/meshcore-kotlin`
(`MeshPicture` / `CotEvents`), GPL-3.0-or-later.

## Status (verified on hardware 2026-12-14)

Running on `chioff-rtr-02`, OpenWrt 25.12.6, aarch64:

- 350 contacts in -> 313 markers out, 127,569 bytes of CoT
- off-box client over the bench LAN: 313 `<event>` elements, **0 XML declarations**
- procd instance supervised, `enable`d for boot
- `a-f-G-I` x286 (repeaters/rooms), `a-f-G-U-C` x27 (companions)

## Install

```sh
scp meshcore-tak-bridge        root@ROUTER:/usr/bin/
scp openwrt/files/meshcore-tak.init   root@ROUTER:/etc/init.d/meshcore-tak
scp openwrt/files/meshcore-tak.config root@ROUTER:/etc/config/meshcore-tak
ssh root@ROUTER '
  chmod 755 /usr/bin/meshcore-tak-bridge /etc/init.d/meshcore-tak
  uci set meshcore-tak.main.enabled=1 && uci commit meshcore-tak
  /etc/init.d/meshcore-tak enable
  /etc/init.d/meshcore-tak start'
```

Requires `kmod-usb-acm` for CDC-ACM radios and/or `kmod-usb-serial-cp210x` for CP210x radios.
For a CP210x device such as the tested Heltec V3, set
`meshcore-tak.main.device` to the enumerated port, typically `/dev/ttyUSB0`,
before starting the service. Kernel packages provide their own module-loading configuration.
Build as a real package with `openwrt/Makefile` in an
SDK — note 25.12+ produces an **.apk**, not an .ipk; the package manager changed.

Cross-compile:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="-s -w" .
```

`go vet` on macOS fails at `syscall.TCGETS` — that constant is Linux-only and the
file is built for the target. The linux/arm64 build is the one that matters.

## UDP multicast (no configuration on the handset)

ATAK listens on the SA group `239.2.3.1:6969` by default. Point the bridge at it and
a device just joins the WLAN -- no server entry, no certificates, no TAK Server:

```
option udp       '239.2.3.1:6969'
option udp_iface 'br-lan'          # 🔴 see below
```

Measured on `chioff-rtr-02`: **313 markers, 313 unique UIDs, 0 lost**, one event per
datagram, 348-473 bytes each, a full sweep in 1.75 s.

Three things that will cost you an evening if you skip them:

1. **One event per datagram.** ATAK treats a datagram as a single CoT event. The TCP
   path streams `<event>` back to back; do that over UDP and everything after the
   first is silently dropped.
2. **Pin the egress interface.** Multicast does not pick a sensible interface on a
   router -- the kernel may send out the WAN, where no handset will ever see it.
   `udp_iface` sets `IP_MULTICAST_IF`. If markers never arrive, check this first.
3. **Pace the sweep.** Wifi multicast is unacknowledged and transmitted at the lowest
   basic rate. An unpaced burst of a few hundred datagrams loses a large share.
   `udp_pace` defaults to 5 ms, so 313 markers take ~1.6 s.

Both outputs can run at once. `-listen ""` disables TCP and leaves multicast only.

`option udp_ttl '1'` keeps traffic on the local link, which is almost always what you
want; raise it only to deliberately cross a router.

### 🔴 The mesh SA group is protobuf, not XML

This is the fourth thing, and it is the one that actually wastes the evening, because
every symptom says the bridge is working.

ATAK 5.x speaks **TAK Protocol Version 1** -- protobuf behind a `bf 01 bf` magic header
-- on the SA group. A plain CoT XML datagram is **silently discarded**: no parse error,
no warning, nothing in the ATAK log. Here the UDP sweep was confirmed on the wire with
tcpdump on both radios, 313 unique UIDs, zero loss, correct group and port, and ATAK
still showed an empty map.

`udp_format` picks the encoding:

| value | meaning |
|---|---|
| `protobuf` | **default.** TAK Protocol v1. What ATAK 5.x expects. |
| `xml` | legacy CoT XML. Older clients, and readable in tcpdump. |
| `both` | every marker sent twice, once per format. Doubles airtime; mixed fleets only. |

The TCP listener is always XML -- TAK Server negotiates protobuf over a stream, and
that handshake is not implemented here.

The schema in `proto.go` was recovered by capturing a real ATAK 5.8.0.10 self-SA
datagram and decoding it field by field, so the field numbers are observed rather than
guessed. Two traps worth repeating:

- `sendTime` / `startTime` / `staleTime` are uint64 varints in **epoch milliseconds**,
  not the ISO-8601 strings the XML carries. Seconds parse happily and park every marker
  ~56 years in the past: permanently stale, permanently invisible.
- `lat`/`lon`/`hae`/`ce`/`le` are fixed64 **doubles**, not varints and not strings.

Detail elements with no typed protobuf field (remarks, user icons) ride along in
`Detail.xmlDetail` as raw XML, which ATAK merges back into `<detail>`. There is no
protobuf library dependency: the message set is tiny, fixed and write-only.

## Firewall

ATAK clients on an AP-zoned network (here `ahwlan`, input ACCEPT) reach port 8087
with no change.

If the router's management LAN sits in a REJECT zone (on this hardware `eth0` is
in the **wan** zone), add a scoped rule rather than opening the zone:

```sh
uci set firewall.tak_bench=rule
uci set firewall.tak_bench.name='Allow-TAK-Bench'
uci set firewall.tak_bench.src='wan'
uci set firewall.tak_bench.src_ip='192.168.22.0/24'
uci set firewall.tak_bench.proto='tcp'
uci set firewall.tak_bench.dest_port='8087'
uci set firewall.tak_bench.target='ACCEPT'
uci commit firewall && /etc/init.d/firewall reload
```

## 🔴 The self marker: read before enabling

`option self` defaults to **off**, deliberately.

The position in a `SELF_INFO` frame is the node's **last stored advert position,
not a live GPS fix**. A radio that has not acquired since power-up reports wherever
it last ran.

Measured on this hardware: three `SELF_INFO` reads 13 s apart were **byte-identical**
at `37.710002,-121.924680` (Dublin, CA) while the radio sat in Illinois. Publishing
that unconditionally plants the router 2,900 km from where it is.

| mode | behaviour |
|---|---|
| `off` | no marker for this router (default) |
| `fixed` | publish at `self_lat`/`self_lon`. **Correct for a fixed install.** The init script refuses to start if either is missing. |
| `radio` | use the radio's reported position. Only if its GPS is known good; remarks are tagged "may be stale". |

### Heltec V3 and radios without GPS

A Heltec V3 with no GPS or another companion radio that has no location provider
does not report a live fix. Its `SELF_INFO` position is the static advert position
stored in the radio preferences, or a stale saved value if that preference has not
been set.

For a fixed test or installation, set `option self 'fixed'` and enter the surveyed
house or site coordinates in `self_lat` and `self_lon`. Do not use `radio` mode or
enable NMEA/gpsd for a radio that reports `NO GPS`. The bridge will publish the
fixed marker even though the radio has no GPS data.

When the optional status listener is enabled, inspect the reported coordinates
with `/selfinfo?refresh=1`. An unchanged position alone does not establish a
live GPS fix. The fixed bridge marker should use surveyed coordinates rather than
relying on a possibly stale radio advert.

The same caching explains stale peers: a companion carries adverts from wherever it
last ran (this one holds Bay Area repeaters dated 2024-09-11). `option max_age '72h'`
hides them without touching the radio.

## Protocol notes

- Companion framing: host->device `0x3C` + len LE16 + payload; device->host `0x3E`.
  No CRC. 8192 B max.
- Serial must be opened blocking (`min 1 time 0`). busybox `stty min 0 time 10`
  returns false silence ~1 s in, before the radio answers.
- The TAK stream is bare `<event>` elements with **no XML declaration**. ATAK drops
  every event after the first if declarations appear.
- A contact at 0,0 is "unset", not the Gulf of Guinea — never plotted.

## Config reference

See `openwrt/files/meshcore-tak.config`; every option is commented.

### Marker icons

Repeaters use ATAK's built-in Responder Icons radio symbol and room servers use
the Default iconset's white office symbol. Their CoT types remain installations;
companions and sensors are unchanged. The icon paths must exist on each client:
if an ATAK installation lacks those iconsets, install them or select another
available path.

Set `repeater_icon` or `room_icon` to an ATAK `iconset-uid/group/filename` path
to override the corresponding icon. Leave the option empty for the bridge
default, or set it to `none` to use the ordinary CoT installation symbol.
Restart the bridge after changing settings. The command-line equivalents are
`-repeater-icon` and `-room-icon`; they also accept `none`.

## License and attribution

GPL-3.0-or-later. See `LICENSE`.

Marker selection and CoT field mapping (`picture.go`, `cot.go`) are a Go port of
`MeshPicture` and `CotEvents` from
[Colorado-Mesh/meshcore-kotlin](https://github.com/Colorado-Mesh/meshcore-kotlin)
and the design of
[Colorado-Mesh/meshcore-tak-bridge](https://github.com/Colorado-Mesh/meshcore-tak-bridge),
both GPL-3.0. This project is licensed GPL-3.0-or-later for that reason.

UID scheme, CoT atom choice per advert type, team/role, stale and refresh timings,
and the messageable `*:-1:stcp` endpoint all follow that upstream so markers stay
consistent between implementations.

Companion protocol: <https://docs.meshcore.io/companion_protocol/>
