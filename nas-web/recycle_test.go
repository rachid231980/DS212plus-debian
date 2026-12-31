package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, p, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkTrash(t *testing.T) {
	a, h, c, data := setup(t)
	bin := filepath.Join(data, "Fotos", trashDir)
	write(t, filepath.Join(data, "Fotos", "2025", "da.jpg"), "bleibt")
	write(t, filepath.Join(bin, "a.jpg"), "eins")
	write(t, filepath.Join(bin, "Copy #1 of a.jpg"), "zwei")
	write(t, filepath.Join(bin, "2025", "b.jpg"), "b")
	write(t, filepath.Join(bin, "Urlaub", "c.jpg"), "c")
	write(t, filepath.Join(bin, "Urlaub", "Meer", "d.jpg"), "d")
	old := time.Now().Add(-400 * 24 * time.Hour) // altes Foto, eben gelöscht
	os.Chtimes(filepath.Join(bin, "a.jpg"), old, old)
	body := do(h, c, "GET", "/papierkorb", "", nil).Body.String()
	for _, want := range []string{"aus Fotos ·", "aus Fotos/2025 ·", ">Urlaub<", "4 Einträge werden"} {
		if !strings.Contains(body, want) {
			t.Errorf("fehlt: %s", want)
		}
	}
	if strings.Contains(body, "Copy #") {
		t.Error("Sambas Zusatzname bleibt stehen")
	}
	if list, _ := os.ReadDir(bin); len(list) != 0 {
		t.Errorf("nicht eingesammelt: %v", list)
	}
	if n := a.purge(30, time.Now()); n != 0 {
		t.Errorf("eben Gelöschtes endgültig entfernt: %d", n)
	}
	for _, m := range regexp.MustCompile(`value="(\d{10,20})"><button class="quiet" aria-label="(b.jpg|Urlaub) `).FindAllStringSubmatch(body, -1) {
		post(h, c, "/papierkorb/zurueck", url.Values{"id": {m[1]}})
	}
	for _, p := range []string{"Fotos/2025/b.jpg", "Fotos/Urlaub/c.jpg", "Fotos/Urlaub/Meer/d.jpg", "Fotos/2025/da.jpg"} {
		if !exists(filepath.Join(data, p)) {
			t.Errorf("fehlt nach dem Wiederherstellen: %s", p)
		}
	}
}

func TestPurge(t *testing.T) {
	a, h, c, data := setup(t)
	now := time.Now().AddDate(1, 0, 0)
	put := func(at time.Time) string {
		id := strconv.FormatInt(at.UnixNano(), 10)
		write(t, filepath.Join(data, "x.txt"), "x")
		if err := a.toTrash("x.txt", ".", "x.txt", id); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(data, trashDir, id)
	}
	gone, fresh, badClock := put(now.Add(-31*24*time.Hour)), put(now.Add(-29*24*time.Hour)), put(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
	if a.purge(0, now) != 0 || !exists(gone) {
		t.Error("„Nie“ löscht trotzdem")
	}
	if a.dev.get().TrashDays != 30 {
		t.Error("Vorgabe ist nicht 30 Tage")
	}
	if n := a.purge(30, now); n != 1 || exists(gone) || !exists(fresh) || !exists(badClock) {
		t.Errorf("Frist: %d %v %v %v", n, exists(gone), exists(fresh), exists(badClock))
	}
	for _, bad := range []string{"", "1", "-7", "x"} {
		if loc := post(h, c, "/papierkorb/frist", url.Values{"tage": {bad}}); !strings.Contains(loc, "fehler=") {
			t.Errorf("Frist %q angenommen", bad)
		}
	}
	post(h, c, "/papierkorb/frist", url.Values{"tage": {"0"}})
	d, err := newDevice(a.dev.file, true)
	if err != nil || d.get().TrashDays != 0 {
		t.Error("„Nie“ nicht gespeichert")
	}
}

func TestHomeAssistant(t *testing.T) {
	a, h, c, _ := setup(t)
	get := func(key, target string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", target, nil)
		if key != "" {
			r.Header.Set("Authorization", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, key := range []string{"", "Bearer ", "Bearer x"} {
		if w := get(key, "/api/status"); w.Code != 401 {
			t.Errorf("%q ohne Zugang: %d", key, w.Code)
		}
	}
	create := func() string {
		w := do(h, c, "POST", "/homeassistant", "application/x-www-form-urlencoded", []byte("handy=iPhone+von+Max"))
		m := regexp.MustCompile(`Bearer ([A-Z2-7]{26})`).FindStringSubmatch(w.Body.String())
		if m == nil || !strings.Contains(w.Body.String(), "notify.mobile_app_iphone_von_max") {
			t.Fatalf("Vorlage: %s", w.Body.String())
		}
		return m[1]
	}
	key := create()
	if b, _ := os.ReadFile(a.dev.file); strings.Contains(string(b), key) {
		t.Error("Schlüssel im Klartext gespeichert")
	}
	var s apiStatus
	json.Unmarshal(get("Bearer "+key, "/api/status").Body.Bytes(), &s)
	if !s.Ready || s.Problems != 0 || s.Temp == nil || *s.Temp != 37 || s.Used != 39 {
		t.Errorf("Werte: %+v", s)
	}
	json.Unmarshal(get("Bearer "+key, "/api/status?stoerung").Body.Bytes(), &s)
	if s.Problems == 0 || !strings.Contains(s.Text, "zu warm") {
		t.Errorf("Störung: %+v", s)
	}
	r := httptest.NewRequest("GET", "/dateien", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != http.StatusSeeOther {
		t.Error("Schlüssel öffnet mehr als die Messwerte")
	}
	next := create()
	if get("Bearer "+key, "/api/status").Code != 401 || get("Bearer "+next, "/api/status").Code != 200 {
		t.Error("alter Schlüssel gilt weiter")
	}
	post(h, c, "/homeassistant/entfernen", url.Values{"sicher": {"ja"}})
	if get("Bearer "+next, "/api/status").Code != 401 {
		t.Error("Zugang nach dem Trennen offen")
	}
}

func TestPasswords(t *testing.T) {
	a, h, c, _ := setup(t)
	other, _ := a.auth.check(testPw)
	change := func(old, pw string) string {
		return post(h, c, "/passwort", url.Values{"alt": {old}, "neu": {pw}})
	}
	for _, bad := range [][2]string{{"falsch", "neues-passwort"}, {testPw, "kurz"}} {
		if loc := change(bad[0], bad[1]); !strings.Contains(loc, "fehler=") {
			t.Errorf("angenommen: %q", bad)
		}
	}
	if loc := change(testPw, "neues-passwort"); strings.Contains(loc, "fehler=") {
		t.Fatal(loc)
	}
	if _, err := a.auth.check(testPw); err == nil {
		t.Error("altes Passwort gilt weiter")
	}
	if l, err := loadAuth(a.auth.file); err != nil || l.verify("neues-passwort") != nil {
		t.Error("neues Passwort nicht gespeichert")
	}
	if do(h, c, "GET", "/dateien", "", nil).Code != 200 || do(h, a.auth.cookie(other, 60), "GET", "/dateien", "", nil).Code != 303 {
		t.Error("nur die eigene Sitzung darf bleiben")
	}
	var calls, stdin string
	a.samba.state = sambaState{Users: []string{"anna"}, Shares: []share{{Name: "Fotos", Readers: []string{"anna"}}, {Name: "Musik", Users: []string{"tom"}}}}
	a.samba.exec = func(in, name string, args ...string) error {
		stdin += in
		calls += name + " " + strings.Join(args, " ") + "|"
		return nil
	}
	person := func(name, pw string) string {
		return post(h, c, "/benutzer/passwort", url.Values{"name": {name}, "passwort": {pw}})
	}
	for _, bad := range [][2]string{{"root", "langgenug1"}, {"anna", "kurz"}, {"anna", "lang\ngenug1"}} {
		if loc := person(bad[0], bad[1]); !strings.Contains(loc, "fehler=") {
			t.Errorf("angenommen: %q", bad)
		}
	}
	person("anna", "langgenug1")
	if stdin != "langgenug1\nlanggenug1\n" || calls != "smbpasswd -s anna|pdbedit -u anna -c [] -z|smbcontrol smbd close-share Fotos|" {
		t.Errorf("%q %q", stdin, calls)
	}
}
