package main

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOnlyHomeNetwork(t *testing.T) {
	for ip, want := range map[string]bool{"127.0.0.1": true, "::1": true, "192.168.1.10": true, "10.1.2.3": true, "172.20.0.1": true, "100.101.102.103": true, "fe80::1": true, "fd84::5": true,
		"8.8.8.8": false, "172.32.0.1": false, "100.128.0.1": false, "192.169.1.1": false, "2001:db8::1": false} {
		if got := atHome(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
	g, now, pc := &gate{}, time.Now(), netip.MustParseAddr("192.168.1.10")
	if len(g.problems(now)) != 0 || g.enter(netip.MustParseAddr("8.8.8.8"), now) || len(g.problems(now)) != 1 || len(g.problems(now.Add(25*time.Hour))) != 0 {
		t.Error("Versuch von außerhalb nicht gemeldet")
	}
	for i := range maxPerDevice {
		if !g.enter(pc, now) {
			t.Fatal(i)
		}
	}
	if g.enter(pc, now) || !g.enter(netip.MustParseAddr("192.168.1.11"), now) {
		t.Error("ein Gerät belegt alles")
	}
	for range maxPerDevice {
		g.leave(pc)
	}
	if !g.enter(pc, now) || g.all != 2 || len(g.open) != 2 {
		t.Errorf("nach dem Trennen: %d %v", g.all, g.open)
	}
}

// Jede Adresse der Oberfläche verlangt die Anmeldung, auch jede, die später dazukommt.
func TestEveryRouteNeedsLogin(t *testing.T) {
	_, h, _, _ := setup(t)
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`"(GET|POST) (/[^"]*)"`).FindAllStringSubmatch(string(src), -1)
	if len(list) < 40 {
		t.Fatal(len(list))
	}
	free := map[string]int{"GET /login": 200, "POST /login": 303, "GET /static/": 200, "GET /api/status": 401}
	for _, m := range list {
		w := do(h, nil, m[1], strings.TrimSuffix(m[2], "{$}"), "application/x-www-form-urlencoded", nil)
		if want, ok := free[m[1]+" "+m[2]]; ok {
			if w.Code != want {
				t.Errorf("%s %s: %d", m[1], m[2], w.Code)
			}
		} else if w.Code != 303 || w.Header().Get("Location") != "/login" {
			t.Errorf("%s %s geht ohne Anmeldung: %d", m[1], m[2], w.Code)
		}
	}
}

func TestForeignLinkShowsNoMessage(t *testing.T) {
	_, h, c, _ := setup(t)
	text := "Konto gesperrt, ruf 0900 an"
	for _, q := range []string{"?fehler=", "?ok=", "?siegel=&ok=", "?siegel=" + genuine("anders", "") + "&ok=", "?siegel=" + genuine("", text) + "&ok="} {
		for _, p := range []string{"/login", "/dateien"} {
			if b := do(h, c, "GET", p+q+url.QueryEscape(text), "", nil).Body.String(); strings.Contains(b, "0900") {
				t.Errorf("%s%s zeigt fremden Text", p, q)
			}
		}
	}
	w := do(h, nil, "POST", "/login", "application/x-www-form-urlencoded", []byte("passwort=falsch"))
	if b := do(h, nil, "GET", w.Header().Get("Location"), "", nil).Body.String(); !strings.Contains(b, "falsches Passwort") {
		t.Error("eigene Meldung fehlt")
	}
}

// Windows liest „\“ in ZIP-Dateien als Ordner.
func TestZipCannotEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("solche Namen gibt es nur unter Linux")
	}
	_, h, c, data := setup(t)
	os.Mkdir(filepath.Join(data, "Stick"), 0o755)
	for _, name := range []string{`a\..\..\..\Autostart\boese.bat`, `<img src=x onerror=alert(1)>.jpg`, `C:\x.exe`} {
		if err := os.WriteFile(filepath.Join(data, "Stick", name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := do(h, c, "GET", "/zip?pfad=Stick", "", nil).Body.Bytes()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(z.File) != 4 {
		t.Fatal(err)
	}
	for _, f := range z.File {
		if strings.Contains(f.Name, `\`) {
			t.Error(f.Name)
		}
	}
	if strings.Contains(do(h, c, "GET", "/dateien?pfad=Stick", "", nil).Body.String(), "<img src=x") {
		t.Error("Dateiname wird als HTML gelesen")
	}
}

// Fremde halten keine Verbindung fest, Angemeldete dürfen beliebig lange übertragen.
func TestTimeLimitOnlyForStrangers(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		_, h, c, data := setup(t)
		srv := httptest.NewUnstartedServer(nil)
		srv.Config = webServer(h)
		srv.Config.ReadTimeout, srv.Config.WriteTimeout = 400*time.Millisecond, 400*time.Millisecond
		srv.EnableHTTP2 = h2
		srv.StartTLS()
		defer srv.Close()
		client := srv.Client()
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

		slow := func(target string, jar *http.Cookie, head, tail string) (*http.Response, error) {
			r, w := io.Pipe()
			go func() {
				io.WriteString(w, head)
				for range 12 {
					time.Sleep(100 * time.Millisecond)
					if _, err := w.Write(make([]byte, 1000)); err != nil {
						return
					}
				}
				io.WriteString(w, tail)
				w.Close()
			}()
			req, _ := http.NewRequest("POST", srv.URL+target, r)
			req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
			if jar != nil {
				req.AddCookie(jar)
			}
			return client.Do(req)
		}
		res, err := slow("/upload?pfad=.", c, "--x\r\nContent-Disposition: form-data; name=\"datei\"; filename=\"lang.bin\"\r\n\r\n", "\r\n--x--\r\n")
		if err != nil {
			t.Fatal(h2, err)
		}
		res.Body.Close()
		if b, _ := os.ReadFile(filepath.Join(data, "lang.bin")); len(b) != 12000 {
			t.Errorf("h2=%v: langes Hochladen abgebrochen, %d Bytes, %s", h2, len(b), res.Header.Get("Location"))
		}

		os.WriteFile(filepath.Join(data, "gross.bin"), make([]byte, 24<<20), 0o644)
		req, _ := http.NewRequest("GET", srv.URL+"/download?pfad=gross.bin", nil)
		req.AddCookie(c)
		if res, err = client.Do(req); err != nil {
			t.Fatal(h2, err)
		}
		time.Sleep(900 * time.Millisecond) // Der Empfänger ist langsam, die Puffer sind voll.
		if n, err := io.Copy(io.Discard, res.Body); n != 24<<20 || err != nil {
			t.Errorf("h2=%v: langes Herunterladen abgebrochen: %d %v", h2, n, err)
		}
		res.Body.Close()

		if h2 {
			continue
		}
		for _, half := range []string{"POST /login HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 4000\r\n\r\npass", "POST /upload HTTP/1.1\r\nHost: x\r\nContent-Length: 400000\r\n\r\nx"} {
			conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
			if err != nil {
				t.Fatal(err)
			}
			io.WriteString(conn, half)
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, err = io.Copy(io.Discard, conn)
			if e, ok := err.(net.Error); ok && e.Timeout() {
				t.Errorf("Fremder hält die Verbindung fest: %.20q", half)
			}
			conn.Close()
		}
		conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, "GET /login HTTP/1.1\r\nHost: x\r\nX: "+strings.Repeat("a", 64<<10)+"\r\n\r\n")
		if b, _ := io.ReadAll(conn); !strings.Contains(string(b), " 431 ") {
			t.Errorf("riesige Kopfzeile angenommen: %.60q", b)
		}
		conn.Close()
	}
}

func TestGateClosesAndCounts(t *testing.T) {
	g := &gate{}
	l, err := g.listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := webServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "da") }))
	go srv.Serve(l)
	defer srv.Close()
	var held []net.Conn
	for range maxPerDevice {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	open := func() int { g.mu.Lock(); defer g.mu.Unlock(); return g.all }
	for end := time.Now().Add(3 * time.Second); open() < maxPerDevice && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	alone := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 3 * time.Second}
	if res, err := alone.Get("http://" + l.Addr().String()); err == nil {
		t.Error("eine Verbindung zu viel angenommen", res.Status)
	}
	for _, c := range held {
		c.Close()
	}
	for end := time.Now().Add(3 * time.Second); open() > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if res, err := alone.Get("http://" + l.Addr().String()); err != nil || res.StatusCode != 200 {
		t.Error("nach dem Trennen kommt niemand mehr hinein:", err)
	}
}
