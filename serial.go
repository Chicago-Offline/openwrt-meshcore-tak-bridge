// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

// Companion protocol serial framing, from MeshCore src/helpers/ArduinoSerialInterface.cpp.
// That file is the FIRMWARE side: it writes '>' and listens for '<'. So from the host:
//
//	host   -> device : '<' + len_LSB + len_MSB + payload
//	device -> host   : '>' + len_LSB + len_MSB + payload
const (
	hdrToDevice = '<'
	hdrToHost   = '>'
	maxFrame    = 8192
)

type Serial struct {
	f  *os.File
	mu sync.Mutex
}

func ioctl(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

// OpenSerial puts the port in raw mode with blocking reads (VMIN=1, VTIME=0).
// Note: "stty min 0 time 10" makes a reader return 0 bytes and exit ~1s in, which
// looks exactly like a dead radio. Do not do that.
func OpenSerial(path string) (*Serial, error) {
	f, err := os.OpenFile(path, syscall.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	fd := f.Fd()
	var t syscall.Termios
	if err := ioctl(fd, syscall.TCGETS, unsafe.Pointer(&t)); err != nil {
		f.Close()
		return nil, fmt.Errorf("TCGETS: %w", err)
	}
	t.Iflag = 0
	t.Oflag = 0
	t.Lflag = 0
	t.Cflag = syscall.B115200 | syscall.CS8 | syscall.CREAD | syscall.CLOCAL
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
	t.Ispeed = syscall.B115200
	t.Ospeed = syscall.B115200
	if err := ioctl(fd, syscall.TCSETS, unsafe.Pointer(&t)); err != nil {
		f.Close()
		return nil, fmt.Errorf("TCSETS: %w", err)
	}
	return &Serial{f: f}, nil
}

func (s *Serial) Close() error { return s.f.Close() }

// Send writes one framed command payload.
func (s *Serial) Send(payload []byte) error {
	if len(payload) > maxFrame {
		return fmt.Errorf("frame too long: %d", len(payload))
	}
	buf := make([]byte, 3+len(payload))
	buf[0] = hdrToDevice
	binary.LittleEndian.PutUint16(buf[1:3], uint16(len(payload)))
	copy(buf[3:], payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.f.Write(buf)
	return err
}

// Frames streams device->host payloads. GET_CONTACTS alone returns ~52 KB in one
// unbroken burst, so this is a streaming reader, not read-then-parse.
func (s *Serial) Frames(out chan<- []byte, errc chan<- error) {
	defer close(out)
	r := s.f
	var acc []byte
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			for {
				i := indexByte(acc, hdrToHost)
				if i < 0 {
					if len(acc) > maxFrame {
						acc = nil
					}
					break
				}
				if i > 0 {
					acc = acc[i:] // drop pre-header noise
				}
				if len(acc) < 3 {
					break
				}
				ln := int(binary.LittleEndian.Uint16(acc[1:3]))
				if ln > maxFrame {
					acc = acc[1:] // bogus length, resync past this '>'
					continue
				}
				if len(acc) < 3+ln {
					break
				}
				payload := make([]byte, ln)
				copy(payload, acc[3:3+ln])
				acc = acc[3+ln:]
				out <- payload
			}
		}
		if err != nil {
			if err != io.EOF {
				errc <- err
			}
			return
		}
	}
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}
