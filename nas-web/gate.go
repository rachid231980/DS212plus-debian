// Wer überhaupt bis zur Anmeldung kommt: nur Geräte im Heimnetz, und keines kann das NAS mit Verbindungen überlasten.
package main

import (
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"
)

const (
	strangerTime = 30 * time.Second // so lange darf eine Anfrage ohne Anmeldung dauern
	maxHeader    = 32 << 10         // Go nimmt sonst 1 MB je Verbindung an, das NAS hat nur 512 MB
	maxConns     = 200
	maxPerDevice = 50
)

// webServer begrenzt, was Fremde belegen können. Für Angemeldete hebt auth.require die Zeitgrenzen auf.
func webServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: strangerTime, WriteTimeout: strangerTime,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: maxHeader}
}

type gate struct {
	mu   sync.Mutex
	open map[netip.Addr]int
	all  int
	last time.Time // letzter Versuch von außerhalb
}

func (g *gate) listen(addr string) (net.Listener, error) {
	l, err := net.Listen("tcp", addr)
	return gateListener{l, g}, err
}

type gateListener struct {
	net.Listener
	g *gate
}

func (l gateListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		from, _ := netip.ParseAddrPort(c.RemoteAddr().String())
		ip := from.Addr().Unmap().WithZone("")
		if l.g.enter(ip, time.Now()) {
			return gateConn{c, sync.OnceFunc(func() { l.g.leave(ip) })}, nil
		}
		c.Close()
	}
}

type gateConn struct {
	net.Conn
	leave func()
}

func (c gateConn) Close() error {
	c.leave()
	return c.Conn.Close()
}

func (g *gate) enter(ip netip.Addr, now time.Time) bool {
	home := atHome(ip)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !home {
		if now.Sub(g.last) > time.Hour {
			log.Printf("Zugriff von außerhalb des Heimnetzes abgewiesen: %s", ip)
		}
		g.last = now
		return false
	}
	if g.all >= maxConns || g.open[ip] >= maxPerDevice {
		return false
	}
	if g.open == nil {
		g.open = map[netip.Addr]int{}
	}
	g.open[ip]++
	g.all++
	return true
}

func (g *gate) leave(ip netip.Addr) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.all--
	if g.open[ip]--; g.open[ip] <= 0 {
		delete(g.open, ip)
	}
}

func (g *gate) problems(now time.Time) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last.IsZero() || now.Sub(g.last) > 24*time.Hour {
		return nil
	}
	return []string{"Jemand hat versucht, das NAS aus dem Internet zu öffnen, und wurde abgewiesen. Nimm im Router die Portfreigabe für das NAS weg."}
}

var tailnet = netip.MustParsePrefix("100.64.0.0/10") // Tailscale

func atHome(ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || tailnet.Contains(ip) {
		return true
	}
	// Mit IPv6 haben auch Geräte zu Hause öffentliche Adressen, dann aber aus demselben Netz wie das NAS.
	own, _ := net.InterfaceAddrs()
	return slices.ContainsFunc(own, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && n.Contains(ip.AsSlice())
	})
}
