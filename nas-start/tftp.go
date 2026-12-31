package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TFTP nach RFC 1350, nur Lesen, 512-Byte-Blöcke. Zusatzwünsche des
// Gegenübers werden übergangen, das ist nach RFC 2347 erlaubt.
const (
	opRead  = 1
	opWrite = 2
	opData  = 3
	opAck   = 4
	opError = 5

	blockSize = 512
)

type server struct {
	files  map[string][]byte
	client net.IP
	log    func(string)
	wait   time.Duration // so lange auf eine Bestätigung warten
	tries  int
}

// newServer liest alle Dateien vorab ein. Später wird nichts mehr von der
// Platte geholt, ein Pfad in der Anfrage kann also nichts erreichen.
func newServer(dir string, client net.IP, log func(string)) (*server, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	s := &server{files: map[string][]byte{}, client: client, log: log, wait: time.Second, tries: 15}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if len(b)/blockSize+1 > 65535 {
			return nil, fmt.Errorf("%s ist zu groß für TFTP mit 512-Byte-Blöcken", e.Name())
		}
		s.files[e.Name()] = b
	}
	if len(s.files) == 0 {
		return nil, fmt.Errorf("keine Dateien in %s", dir)
	}
	return s, nil
}

func (s *server) serve(conn *net.UDPConn) {
	buf := make([]byte, 1500)
	cancel := func() {}
	defer func() { cancel() }()
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if !from.IP.Equal(s.client) {
			s.log("ABGELEHNT: Anfrage von " + from.IP.String())
			continue
		}
		name, ok := parseRead(buf[:n])
		if !ok {
			conn.WriteToUDP(errPacket(4, "nur Lesen erlaubt"), from)
			s.log("ABGELEHNT: keine Leseanfrage")
			continue
		}
		data, ok := s.files[name]
		if !ok {
			conn.WriteToUDP(errPacket(1, "Datei nicht gefunden"), from)
			s.log(fmt.Sprintf("FEHLT: %q", name))
			continue
		}
		// Fragt das NAS neu an, hat es die alte Übertragung aufgegeben.
		cancel()
		ctx, stop := context.WithCancel(context.Background())
		cancel = stop
		own := conn.LocalAddr().(*net.UDPAddr).IP
		go s.send(ctx, own, from, name, data)
	}
}

func parseRead(p []byte) (string, bool) {
	if len(p) < 4 || binary.BigEndian.Uint16(p) != opRead {
		return "", false
	}
	parts := bytes.Split(p[2:], []byte{0})
	if len(parts) < 3 || !strings.EqualFold(string(parts[1]), "octet") {
		return "", false
	}
	return string(parts[0]), true
}

func errPacket(code uint16, text string) []byte {
	p := binary.BigEndian.AppendUint16(nil, opError)
	p = binary.BigEndian.AppendUint16(p, code)
	return append(append(p, text...), 0)
}

func (s *server) send(ctx context.Context, own net.IP, to *net.UDPAddr, name string, data []byte) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: own})
	if err != nil {
		s.log("FEHLER: " + err.Error())
		return
	}
	defer conn.Close()
	start, repeats := time.Now(), 0
	s.log(fmt.Sprintf("SENDE: %s, %d Bytes", name, len(data)))
	buf := make([]byte, 600)
	// Der letzte Block ist kürzer als 512 Bytes, notfalls leer.
	for block := 1; ; block++ {
		part := data[(block-1)*blockSize : min(block*blockSize, len(data))]
		p := binary.BigEndian.AppendUint16(nil, opData)
		p = binary.BigEndian.AppendUint16(p, uint16(block))
		p = append(p, part...)
		ok := false
		for try := 0; try < s.tries && !ok; try++ {
			if ctx.Err() != nil {
				s.log("ABGEBROCHEN: " + name + ", das NAS hat neu angefragt")
				return
			}
			if try > 0 {
				repeats++
			}
			conn.WriteToUDP(p, to)
			var failed error
			ok, failed = s.waitAck(conn, buf, to, uint16(block))
			if failed != nil {
				s.log(fmt.Sprintf("ABGEBROCHEN: %s bei Block %d: %v", name, block, failed))
				return
			}
		}
		if !ok {
			s.log(fmt.Sprintf("ABGEBROCHEN: %s bei Block %d, keine Antwort", name, block))
			return
		}
		if len(part) < blockSize {
			break
		}
	}
	s.log(fmt.Sprintf("FERTIG: %s, %d Bytes in %.1f s, %d Wiederholungen", name, len(data), time.Since(start).Seconds(), repeats))
}

// waitAck wartet auf die Bestätigung für diesen Block. Verspätete
// Bestätigungen lösen keine Wiederholung aus.
func (s *server) waitAck(conn *net.UDPConn, buf []byte, to *net.UDPAddr, block uint16) (bool, error) {
	conn.SetReadDeadline(time.Now().Add(s.wait))
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return false, nil
		}
		if err != nil {
			time.Sleep(20 * time.Millisecond)
			return false, nil
		}
		if n < 4 || !from.IP.Equal(to.IP) || from.Port != to.Port {
			continue
		}
		switch binary.BigEndian.Uint16(buf) {
		case opAck:
			if binary.BigEndian.Uint16(buf[2:]) == block {
				return true, nil
			}
		case opError:
			return false, fmt.Errorf("NAS meldet %q", bytes.TrimRight(buf[4:n], "\x00"))
		}
	}
}
