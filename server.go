// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Chicago Offline

package main

import (
	"bytes"
	"log"
	"net"
	"sync"
	"time"
)

// TakServer streams CoT to ATAK clients.
//
// The Android bridge binds 127.0.0.1 and accepts ONE client, because it only ever
// serves the ATAK on the same handset. On a router there is no reason for either
// limit: one radio feeds every ATAK on the WLAN.
type TakServer struct {
	addr    string
	pic     *Picture
	cfg     *Config
	mu      sync.Mutex
	clients map[net.Conn]chan string
}

func NewTakServer(addr string, pic *Picture, cfg *Config) *TakServer {
	return &TakServer{addr: addr, pic: pic, cfg: cfg, clients: map[net.Conn]chan string{}}
}

func (s *TakServer) Serve() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	log.Printf("tak: listening on %s", s.addr)
	go s.refreshLoop()
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("tak: accept: %v", err)
			continue
		}
		go s.handle(c)
	}
}

func (s *TakServer) handle(c net.Conn) {
	out := make(chan string, 2048)
	s.mu.Lock()
	s.clients[c] = out
	n := len(s.clients)
	s.mu.Unlock()
	log.Printf("tak: client %s connected (%d total)", c.RemoteAddr(), n)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range out {
			c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := c.Write([]byte(ev)); err != nil {
				return
			}
		}
	}()

	// A new client gets the whole picture immediately; it has no history.
	evs := s.dump()
	log.Printf("tak: sending %d markers to %s", len(evs), c.RemoteAddr())
	s.sendTo(out, evs...)

	buf := make([]byte, 4096)
	for {
		c.SetReadDeadline(time.Now().Add(5 * time.Minute))
		n, err := c.Read(buf)
		if n > 0 && bytes.Contains(buf[:n], []byte(pingType)) {
			// Keepalive: ATAK pings a quiet connection and drops it without a reply.
			s.sendTo(out, Pong(time.Now()))
		}
		if err != nil {
			break
		}
	}

	// A client that half-closes (or any read error) must not discard queued events:
	// unregister, close the queue, let the writer drain, THEN close the socket.
	s.mu.Lock()
	delete(s.clients, c)
	s.mu.Unlock()
	close(out)
	wg.Wait()
	c.Close()
	log.Printf("tak: client %s gone", c.RemoteAddr())
}

func (s *TakServer) dump() []string {
	now := time.Now()
	ms := s.pic.Markers(s.cfg, now)
	evs := make([]string, 0, len(ms))
	for _, m := range ms {
		evs = append(evs, Marker(m, now))
	}
	return evs
}

func (s *TakServer) sendTo(out chan string, evs ...string) {
	for _, e := range evs {
		select {
		case out <- e:
		default: // slow client: drop rather than stall the radio reader
		}
	}
}

// refreshLoop re-sends every marker before ATAK's 10 minute stale window expires.
func (s *TakServer) refreshLoop() {
	t := time.NewTicker(s.cfg.Refresh)
	defer t.Stop()
	for range t.C {
		evs := s.dump()
		if len(evs) == 0 {
			continue
		}
		s.mu.Lock()
		for _, out := range s.clients {
			s.sendTo(out, evs...)
		}
		n := len(s.clients)
		s.mu.Unlock()
		if n > 0 {
			log.Printf("tak: refreshed %d markers to %d client(s)", len(evs), n)
		}
	}
}

func (s *TakServer) Broadcast(evs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, out := range s.clients {
		s.sendTo(out, evs...)
	}
}
