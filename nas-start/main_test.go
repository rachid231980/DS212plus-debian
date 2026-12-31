package main

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeKernel(n int) []byte {
	k := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(k)
	binary.LittleEndian.PutUint32(k[0x24:], 0x016f2818)
	binary.LittleEndian.PutUint32(k[0x28:], 0)
	binary.LittleEndian.PutUint32(k[0x2c:], uint32(n))
	return k
}

func fakeDTB(n int) []byte {
	d := make([]byte, n)
	binary.BigEndian.PutUint32(d, 0xd00dfeed)
	binary.BigEndian.PutUint32(d[4:], uint32(n))
	return d
}

func TestImage(t *testing.T) {
	k, d := fakeKernel(4096), fakeDTB(100)
	img, err := buildImage(k, d, strings.Repeat("x", 50), time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	i, err := readImage(img)
	if err != nil {
		t.Fatal(err)
	}
	if i.Size != 4196 || i.Load != 0x8000 || i.Entry != 0x8000 || len(i.Name) != 31 {
		t.Errorf("Vorspann falsch: %+v", i)
	}
	if !bytes.Equal(img[64:64+4096], k) || !bytes.Equal(img[64+4096:], d) {
		t.Error("Kernel und Gerätebeschreibung stehen nicht hintereinander")
	}
	img[100] ^= 1
	if _, err := readImage(img); err == nil {
		t.Error("Schaden an den Daten nicht erkannt")
	}
	for name, f := range map[string]func() ([]byte, []byte){
		"kein Kernel":          func() ([]byte, []byte) { return make([]byte, 4096), d },
		"Kernel abgeschnitten": func() ([]byte, []byte) { return k[:4000], d },
		"DTB abgeschnitten":    func() ([]byte, []byte) { return k, d[:90] },
		"zu groß":              func() ([]byte, []byte) { return fakeKernel(maxImageData), d },
	} {
		kk, dd := f()
		if _, err := buildImage(kk, dd, "", time.Now()); err == nil {
			t.Errorf("%s: kein Fehler", name)
		}
	}
}

// Gegenprobe am echten Synology-Kernel, falls die Flash-Sicherung da ist.
func TestStockImage(t *testing.T) {
	b, err := os.ReadFile("../flash-sicherung/spi_flash.bin")
	if err != nil {
		t.Skip("keine Flash-Sicherung")
	}
	i, err := readImage(b[0x80000:0x280000])
	if err != nil {
		t.Fatal(err)
	}
	if i.Load != kernelLoad || i.Entry != kernelLoad || i.OS != 5 || i.Arch != 2 || i.Type != 2 || i.Packed != 0 {
		t.Errorf("Original hat andere Werte: %+v", i)
	}
}

type testLog struct {
	sync.Mutex
	lines []string
}

func (l *testLog) add(s string) { l.Lock(); l.lines = append(l.lines, s); l.Unlock() }
func (l *testLog) has(s string) bool {
	for i := 0; i < 100; i++ {
		l.Lock()
		all := strings.Join(l.lines, "\n")
		l.Unlock()
		if strings.Contains(all, s) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func startServer(t *testing.T, files map[string][]byte, client string) (*net.UDPAddr, *testLog) {
	t.Helper()
	dir := t.TempDir()
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &testLog{}
	s, err := newServer(dir, net.ParseIP(client), l.add)
	if err != nil {
		t.Fatal(err)
	}
	s.wait, s.tries = 60*time.Millisecond, 5
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go s.serve(conn)
	return conn.LocalAddr().(*net.UDPAddr), l
}

func request(op byte, name string, extra ...string) []byte {
	p := append([]byte{0, op}, name...)
	p = append(append(p, 0), "octet\x00"...)
	for _, e := range extra {
		p = append(append(p, e...), 0)
	}
	return p
}

// fetch verhält sich wie das U-Boot im NAS. drop lässt Bestätigungen verloren gehen.
func fetch(t *testing.T, srv *net.UDPAddr, req []byte, drop func(block int) bool) ([]byte, int) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.WriteToUDP(req, srv)
	var out []byte
	buf := make([]byte, 600)
	for want := 1; ; {
		c.SetReadDeadline(time.Now().Add(time.Second))
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			return out, -1
		}
		if buf[1] == opError {
			return nil, int(binary.BigEndian.Uint16(buf[2:]))
		}
		b := int(binary.BigEndian.Uint16(buf[2:]))
		if b == want {
			out = append(out, buf[4:n]...)
			want++
		}
		if drop != nil && drop(b) {
			continue
		}
		c.WriteToUDP([]byte{0, opAck, buf[2], buf[3]}, from)
		if n < 4+blockSize && b == want-1 {
			return out, 0
		}
	}
}

func TestTransfer(t *testing.T) {
	big := make([]byte, 300_001)
	rand.New(rand.NewSource(2)).Read(big)
	files := map[string][]byte{"gross": big, "genau": big[:1024], "leer": {}, "klein": big[:5]}
	srv, l := startServer(t, files, "127.0.0.1")
	for name, want := range files {
		// U-Boot 1.1.4 hängt den Wunsch "timeout" an.
		got, code := fetch(t, srv, request(opRead, name, "timeout", "5"), nil)
		if code != 0 || !bytes.Equal(got, want) {
			t.Errorf("%s: Code %d, %d statt %d Bytes", name, code, len(got), len(want))
		}
	}
	lost := map[int]bool{}
	got, code := fetch(t, srv, request(opRead, "gross"), func(b int) bool {
		if b%100 == 0 && !lost[b] {
			lost[b] = true
			return true
		}
		return false
	})
	if code != 0 || !bytes.Equal(got, big) {
		t.Errorf("mit Verlusten: Code %d, %d Bytes", code, len(got))
	}
	if !l.has("5 Wiederholungen") {
		t.Error("Wiederholungen nicht gezählt")
	}
}

func TestRefused(t *testing.T) {
	srv, l := startServer(t, map[string][]byte{"uImage": []byte("x")}, "127.0.0.1")
	if _, code := fetch(t, srv, request(opWrite, "uImage"), nil); code != 4 {
		t.Errorf("Schreiben: Code %d", code)
	}
	for _, n := range []string{"fehlt", "../main.go", `..\main.go`, "/uImage", "C:/Windows/win.ini", ""} {
		if _, code := fetch(t, srv, request(opRead, n), nil); code != 1 {
			t.Errorf("%q: Code %d", n, code)
		}
	}
	if _, code := fetch(t, srv, []byte{0, opRead, 'x'}, nil); code != 4 {
		t.Errorf("kaputte Anfrage: Code %d", code)
	}
	// Danach geht es normal weiter.
	if got, code := fetch(t, srv, request(opRead, "uImage"), nil); code != 0 || string(got) != "x" {
		t.Errorf("nach Fehlern: Code %d", code)
	}
	// Ein fremdes Gerät bekommt gar keine Antwort.
	srv2, l2 := startServer(t, map[string][]byte{"uImage": []byte("x")}, "192.0.2.1")
	if _, code := fetch(t, srv2, request(opRead, "uImage"), nil); code != -1 {
		t.Errorf("fremdes Gerät: Code %d", code)
	}
	if !l2.has("ABGELEHNT: Anfrage von 127.0.0.1") || !l.has("FEHLT") {
		t.Error("Meldungen fehlen")
	}
}

func TestClientGone(t *testing.T) {
	big := make([]byte, 100_000)
	srv, l := startServer(t, map[string][]byte{"uImage": big}, "127.0.0.1")
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	c.WriteToUDP(request(opRead, "uImage"), srv)
	c.ReadFromUDP(make([]byte, 600))
	c.Close()
	if !l.has("keine Antwort") {
		t.Error("gibt nicht auf, wenn das NAS weg ist")
	}
	if got, code := fetch(t, srv, request(opRead, "uImage"), nil); code != 0 || len(got) != len(big) {
		t.Errorf("neuer Versuch: Code %d, %d Bytes", code, len(got))
	}
}

func TestFixDTB(t *testing.T) {
	dtb, err := os.ReadFile("../debian-start/original/kirkwood-ds212.dtb")
	if err != nil {
		t.Skip("keine Debian-Dateien")
	}
	out, err := fixDTB(dtb, 1)
	if err != nil {
		t.Fatal(err)
	}
	read := func(b []byte) map[string]string {
		m := map[string]string{}
		if err := walkDTB(b, func(path []string, name string, at, size int) error {
			m[strings.Join(append(slices.Clone(path), name), "/")] = string(b[at : at+size])
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return m
	}
	before, after := read(dtb), read(out)
	want := map[string]string{"ethernet-phy@0/reg": "\x00\x00\x00\x01", "rs5c372@32/status": "okay\x00", "s35390a@30/status": "fail\x00", "gpio-fan-100-15-35-1/status": "fail\x00"}
	changed := 0
	for k, v := range before {
		now, ok := after[k]
		switch {
		case !ok:
			t.Errorf("%s fehlt", k)
		case now != v:
			parts := strings.Split(k, "/")
			if w := want[strings.Join(parts[len(parts)-2:], "/")]; w != now {
				t.Errorf("%s: %q statt %q", k, now, w)
			}
			changed++
		}
	}
	if len(out) != len(dtb) || changed != 4 || len(after) != len(before) {
		t.Errorf("geändert %d, Eigenschaften %d statt %d", changed, len(after), len(before))
	}
	if _, err := fixDTB(out, 1); err == nil {
		t.Error("schon geänderte Datei nicht erkannt")
	}
	for _, n := range []int{0, 39, 5000, len(dtb) - 1} {
		if _, err := fixDTB(dtb[:n], 1); err == nil {
			t.Errorf("abgeschnitten bei %d: kein Fehler", n)
		}
	}
	for i := 40; i < len(dtb); i += 7 { // darf bei Schäden nie abstürzen
		b := bytes.Clone(dtb)
		b[i] ^= 0xff
		fixDTB(b, 1)
	}
}
