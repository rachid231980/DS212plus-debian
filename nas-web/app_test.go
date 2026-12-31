package main

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testPw = "nur-fuer-den-test"

func setup(t *testing.T) (*app, http.Handler, *http.Cookie, string) {
	t.Helper()
	base := t.TempDir()
	data := filepath.Join(base, "daten")
	os.Mkdir(data, 0o755)
	os.WriteFile(filepath.Join(base, "geheim.txt"), []byte("GEHEIM"), 0o600)
	pw := filepath.Join(base, "pw")
	if err := savePassword(pw, testPw); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(data, pw, base, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.data.Close() })
	token, err := a.auth.check(testPw)
	if err != nil {
		t.Fatal(err)
	}
	return a, a.routes(), a.auth.cookie(token, 60), data
}

func do(h http.Handler, c *http.Cookie, method, target, ctype string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, bytes.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func post(h http.Handler, c *http.Cookie, target string, v url.Values) string {
	w := do(h, c, "POST", target, "application/x-www-form-urlencoded", []byte(v.Encode()))
	loc, _ := url.QueryUnescape(w.Header().Get("Location"))
	return loc
}

func TestPagesNeedLogin(t *testing.T) {
	_, h, c, _ := setup(t)
	for _, p := range []string{"/", "/dateien", "/download?pfad=x", "/zip?pfad=x", "/zentrale", "/papierkorb", "/freigaben", "/system", "/usb/auswahl"} {
		if w := do(h, nil, "GET", p, "", nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
			t.Errorf("%s ohne Login: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/dateien", "/zentrale", "/papierkorb", "/freigaben", "/system"} {
		w := do(h, c, "GET", p, "", nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "</html>") {
			t.Errorf("%s mit Login: %d", p, w.Code)
		}
	}
}

func TestLockAfterFailures(t *testing.T) {
	a, _, _, _ := setup(t)
	for range maxFails {
		a.auth.check("falsch")
	}
	if _, err := a.auth.check(testPw); err == nil {
		t.Fatal("nach 5 Fehlversuchen nicht gesperrt")
	}
}

func TestCrossOriginBlocked(t *testing.T) {
	_, h, c, _ := setup(t)
	r := httptest.NewRequest("POST", "/system", strings.NewReader("aktion=poweroff&sicher=ja"))
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("fremde Seite durfte senden: %d", w.Code)
	}
}

func TestNoEscapeFromDataDir(t *testing.T) {
	_, h, c, _ := setup(t)
	for _, p := range []string{"../geheim.txt", "a/../../geheim.txt", `..\geheim.txt`, "/../geheim.txt"} {
		w := do(h, c, "GET", "/download?pfad="+url.QueryEscape(p), "", nil)
		if strings.Contains(w.Body.String(), "GEHEIM") {
			t.Errorf("Ausbruch mit %q", p)
		}
	}
}

func TestUploadNeverOverwrites(t *testing.T) {
	_, h, c, data := setup(t)
	send := func(name, content string) string {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		f, _ := m.CreateFormFile("datei", name)
		f.Write([]byte(content))
		m.Close()
		w := do(h, c, "POST", "/upload?pfad=.", m.FormDataContentType(), b.Bytes())
		loc, _ := url.QueryUnescape(w.Header().Get("Location"))
		return loc
	}
	send("foto.jpg", "erstes")
	if loc := send("foto.jpg", "zweites"); !strings.Contains(loc, "fehler=") {
		t.Errorf("kein Fehler beim zweiten Upload: %s", loc)
	}
	got, _ := os.ReadFile(filepath.Join(data, "foto.jpg"))
	if string(got) != "erstes" {
		t.Errorf("Inhalt: %q", got)
	}
	send("../raus.txt", "x")
	if _, err := os.Stat(filepath.Join(data, "..", "raus.txt")); err == nil {
		t.Error("Upload außerhalb des Datenordners")
	}
}

func TestSharesAndUsers(t *testing.T) {
	a, h, c, data := setup(t)
	var calls []string
	var stdin string
	a.samba.exec = func(in, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		stdin += in
		return nil
	}
	for _, bad := range []string{"root", "Max", "a b", "x;reboot", "-x", dataUser} {
		if a.samba.addUser(bad, "langgenug1") == nil {
			t.Errorf("Benutzername %q angenommen", bad)
		}
	}
	post(h, c, "/benutzer/neu", url.Values{"name": {"anna"}, "passwort": {"geheim-geheim"}})
	if !strings.Contains(stdin, "geheim-geheim") || strings.Contains(strings.Join(calls, "|"), "geheim-geheim") {
		t.Error("Passwort muss über stdin gehen, nie als Argument")
	}
	for _, f := range []string{"Fotos", "Mein Ordner", "a%b", "global", "-=Global=-", "-==-", "zwei  Leer", "lost+found", "-= Fotos =-", "Fotos/Innen"} {
		os.Mkdir(filepath.Join(data, f), 0o755)
	}
	right := func(user, folder, want string) string {
		return post(h, c, "/freigaben/rechte", url.Values{"name": {user}, "ordner:" + folder: {want}})
	}
	for _, bad := range [][3]string{{"fremd", "Fotos", readWrite}, {"anna", "global", readWrite}, {"anna", "a%b", readOnly}, {"anna", "-=Global=-", readOnly},
		{"anna", "-==-", readOnly}, {"anna", "zwei  Leer", readOnly}, {"anna", "lost+found", readOnly}, {"anna", "Fotos/Innen", readOnly}, {"anna", "Fotos/../Fotos", readOnly},
		{"anna", "a\nx", readOnly}, {"anna", "gibtsnicht", readOnly}, {"anna", "..", readOnly}, {"anna", "Fotos", "alles"}} {
		if loc := right(bad[0], bad[1], bad[2]); !strings.Contains(loc, "fehler=") {
			t.Errorf("angenommen: %q", bad)
		}
	}
	if len(a.samba.state.Shares) != 0 {
		t.Fatalf("Freigaben trotz Fehler: %+v", a.samba.state.Shares)
	}
	post(h, c, "/benutzer/neu", url.Values{"name": {"Tom"}, "passwort": {"geheim-geheim"}, "ordner": {"ja"}})
	right("anna", "Fotos", readWrite)
	right("tom", "Fotos", readOnly)
	right("anna", "Mein Ordner", readOnly)
	conf := func() string {
		b, _ := os.ReadFile(filepath.Join(a.samba.dir, "nas-web-shares.conf"))
		return string(b)
	}
	for _, want := range []string{"[Fotos]", "valid users = anna tom\n   read only = yes\n   write list = anna\n", "[Tom]", "[Mein Ordner]"} {
		if !strings.Contains(conf(), want) {
			t.Errorf("fehlt %q in %s", want, conf())
		}
	}
	// Weniger Rechte müssen offene Verbindungen trennen, und ohne Benutzer verschwindet die Freigabe.
	calls = nil
	right("anna", "Mein Ordner", noAccess)
	if strings.Contains(conf(), "Mein Ordner") || !strings.Contains(strings.Join(calls, "|"), "close-share Mein Ordner") {
		t.Errorf("Entzug: %v %s", calls, conf())
	}
	// Sonderzeichen fehlen nur im Netzwerknamen, der Pfad bleibt. Zwei Ordner mit gleichem Netzwerknamen gehen nicht.
	if loc := right("anna", "-= Fotos =-", readOnly); !strings.Contains(loc, "fehler=") {
		t.Error("gleicher Name im Netzwerk angenommen")
	}
	os.Mkdir(filepath.Join(data, "-= UrlaubBilder =-"), 0o755)
	right("anna", "-= UrlaubBilder =-", readWrite)
	if !strings.Contains(conf(), "[UrlaubBilder]\n   path = "+strings.TrimRight(a.samba.dataDir, "/")+"/-= UrlaubBilder =-\n") {
		t.Errorf("Sonderzeichen: %s", conf())
	}
	r := httptest.NewRequest("GET", "/freigaben", nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "Im Netzwerk: UrlaubBilder") {
		t.Error("Netzwerkname fehlt auf der Seite")
	}
	calls = nil
	right("anna", "-= UrlaubBilder =-", noAccess)
	if strings.Contains(conf(), "UrlaubBilder") || !strings.Contains(strings.Join(calls, "|"), "close-share UrlaubBilder") {
		t.Errorf("Entzug mit Sonderzeichen: %v", calls)
	}
	// Ein vorhandener Ordner wird mit einer neuen Person nie ungefragt freigegeben.
	if loc := post(h, c, "/benutzer/neu", url.Values{"name": {"Fotos"}, "passwort": {"geheim-geheim"}, "ordner": {"ja"}}); !strings.Contains(loc, "fehler=") || strings.Contains(conf(), "fotos") {
		t.Errorf("fremder Ordner freigegeben: %s", loc)
	}
	if loc := post(h, c, "/benutzer/loeschen", url.Values{"name": {"anna"}}); !strings.Contains(loc, "fehler=") {
		t.Error("Löschen ohne Bestätigung")
	}
	post(h, c, "/benutzer/loeschen", url.Values{"name": {"anna"}, "sicher": {"ja"}})
	if strings.Contains(conf(), "anna") || !strings.Contains(conf(), "valid users = tom") {
		t.Errorf("Rechte nach dem Löschen: %s", conf())
	}
	if _, err := os.Stat(filepath.Join(data, "Fotos")); err != nil {
		t.Error("Ordner wurde gelöscht")
	}
	// Altes Format: "nur lesen" galt für alle.
	os.WriteFile(a.samba.stateFile(), []byte(`{"users":["x1"],"shares":[{"name":"Alt","users":["x1"],"readOnly":true}]}`), 0o644)
	old, err := newSamba(a.samba.dir, data, true)
	if err != nil || old.state.Shares[0].access("x1") != readOnly {
		t.Errorf("altes Format: %+v %v", old, err)
	}
}

func TestParsers(t *testing.T) {
	m := parseMeminfo("MemTotal: 1000 kB\nMemAvailable: 250 kB\n")
	if m.Percent() != 75 {
		t.Errorf("RAM: %d %%", m.Percent())
	}
	d := parseSmart("/dev/sda", []byte(`{"model_name":"X","smart_status":{"passed":false},"temperature":{"current":41}}`))
	if d.Status != "FEHLER" || d.Temp != 41 {
		t.Errorf("SMART: %+v", d)
	}
	if d := parseSmart("/dev/sda", nil); d.Status != "unbekannt" {
		t.Errorf("leere Ausgabe: %+v", d)
	}
}

func TestDownload(t *testing.T) {
	_, h, c, data := setup(t)
	os.WriteFile(filepath.Join(data, "a.html"), []byte("<script>1</script>"), 0o644)
	w := do(h, c, "GET", "/download?pfad=a.html", "", nil)
	if w.Code != 200 || w.Body.String() != "<script>1</script>" {
		t.Fatalf("Download: %d %q", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Error("HTML würde im Browser ausgeführt")
	}
}

// Eine doppelte oder unmögliche Datei darf die übrigen nicht aufhalten.
func TestUploadSkipsDuplicates(t *testing.T) {
	a, h, c, data := setup(t)
	write(t, filepath.Join(data, "b.jpg"), "alt")
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for _, name := range []string{"a.jpg", "b.jpg", "x?.jpg", "c.jpg"} {
		f, _ := m.CreateFormFile("datei", name)
		f.Write([]byte("neu"))
	}
	m.Close()
	w := do(h, c, "POST", "/upload?pfad=.", m.FormDataContentType(), b.Bytes())
	loc, _ := url.QueryUnescape(w.Header().Get("Location"))
	if !strings.Contains(loc, "2 Dateien hochgeladen. Schon vorhanden und nicht überschrieben: b.jpg.") || !strings.Contains(loc, "nicht möglich: x?.jpg") {
		t.Error(loc)
	}
	for name, want := range map[string]string{"a.jpg": "neu", "b.jpg": "alt", "c.jpg": "neu"} {
		if got, _ := os.ReadFile(filepath.Join(data, name)); string(got) != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(data, uploadDir)); len(left) != 0 {
		t.Error("halbe Dateien bleiben liegen")
	}
	// Bricht die Übertragung ab, darf keine halbe Datei unter dem richtigen Namen stehen.
	do(h, c, "POST", "/upload?pfad=.", m.FormDataContentType(), []byte("--"+m.Boundary()+"\r\nContent-Disposition: form-data; name=\"datei\"; filename=\"halb.jpg\"\r\n\r\nabc"))
	if _, err := a.data.Lstat("halb.jpg"); err == nil {
		t.Error("halbe Datei sichtbar")
	}
}

func TestSystemFoldersHidden(t *testing.T) {
	_, h, c, data := setup(t)
	os.MkdirAll(filepath.Join(data, "lost+found"), 0o755)
	write(t, filepath.Join(data, "lost+found", "x.txt"), "x")
	for _, p := range []string{"/dateien", "/freigaben"} {
		if b := do(h, c, "GET", p, "", nil).Body.String(); strings.Contains(b, "lost") {
			t.Errorf("%s zeigt lost+found", p)
		}
	}
	for _, p := range []string{"/dateien?pfad=lost%2Bfound", "/download?pfad=lost%2Bfound/x.txt"} {
		if w := do(h, c, "GET", p, "", nil); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestRedirectToHTTPS(t *testing.T) {
	for host, want := range map[string]string{"nas": "https://nas/x?a=b", "192.168.1.50:80": "https://192.168.1.50/x?a=b", "[fd00::1]:80": "https://[fd00::1]/x?a=b"} {
		r := httptest.NewRequest("GET", "/x?a=b", nil)
		r.Host = host
		w := httptest.NewRecorder()
		toHTTPS(w, r)
		if got := w.Header().Get("Location"); w.Code != 307 || got != want {
			t.Errorf("%s: %d %s", host, w.Code, got)
		}
	}
}
