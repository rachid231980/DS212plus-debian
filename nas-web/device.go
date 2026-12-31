// Was nur die DS212+ betrifft: Schächte, Ruhezustand, Wake-on-LAN, Lüftertest.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const bays = 2

type blockDev struct {
	Dev string
	Bay int // 1 oder 2, 0 = kein Schacht
	USB bool
}

// Die Schächte hängen am SATA-Baustein im Prozessor. Ein zweiter für andere Anschlüsse zählt
// bei ataN mit, am Gerät sind es deshalb ata5 und ata6. Die Nummer des Anschlusses bleibt 1 und 2.
var bayRe = regexp.MustCompile(`/f1080000\.sata/(ata\d+)/`)

// parseBlock liest aus dem sysfs-Pfad, wo eine Platte steckt.
// Anschluss 1 ist der erste Schacht (am Gerät geprüft).
func parseBlock(dev, target string, port func(ata string) string) blockDev {
	target = filepath.ToSlash(target)
	b := blockDev{Dev: dev, USB: strings.Contains(target, "/usb")}
	if m := bayRe.FindStringSubmatch(target); m != nil {
		if n, _ := strconv.Atoi(port(m[1])); n >= 1 && n <= bays {
			b.Bay = n
		}
	}
	return b
}

func blockDevs() []blockDev {
	var list []blockDev
	devs, _ := filepath.Glob("/dev/sd?")
	for _, dev := range devs {
		target, _ := filepath.EvalSymlinks("/sys/block/" + filepath.Base(dev))
		list = append(list, parseBlock(dev, target, ataPort))
	}
	return list
}

func ataPort(ata string) string {
	b, _ := os.ReadFile("/sys/class/ata_port/" + ata + "/port_no")
	return strings.TrimSpace(string(b))
}

// noMedium: ein Kartenleser ohne Karte.
func noMedium(dev string) bool {
	b, err := os.ReadFile("/sys/block/" + filepath.Base(dev) + "/size")
	return err == nil && strings.TrimSpace(string(b)) == "0"
}

// Ruhezustand in Minuten und der passende Wert für hdparm -S. DSM nutzt 20 Minuten.
var spindown = map[int]int{0: 0, 10: 120, 20: 240, 60: 242}

type settings struct {
	Spindown  int       `json:"spindown"`
	WOL       bool      `json:"wol"`
	FanResult string    `json:"fanResult"` // "ja", "nein" oder leer = nie geprüft
	FanDate   string    `json:"fanDate"`
	TrashDays int       `json:"trashDays"` // 0 = nie
	HAKey     string    `json:"haKey"`     // SHA-256 des Schlüssels für Home Assistant
	TV        []string  `json:"tv"`        // Ordner, die am Fernseher zu sehen sind
	USBOff    bool      `json:"usbOff"`    // nicht von selbst kopieren
	USBSkip   []usbSkip `json:"usbSkip"`   // von diesen nie
	Stores    []store   `json:"speicher"`  // externe Platten als fester Speicher

	Backups    []backupDisk `json:"sicherung"`
	BackupSkip []string     `json:"ohneSicherung"` // Ordner, die nicht gesichert werden
	Check      checkState   `json:"pruefung"`
}

type device struct {
	mu      sync.Mutex
	file    string
	s       settings
	testing bool      // Lüftertest läuft
	asked   bool      // Antwort zum Lüftertest steht aus
	haSeen  time.Time // letzte Abfrage durch Home Assistant
	fan     fanDev
	exec    func(name string, args ...string) error
}

func newDevice(file string, demo bool) (*device, error) {
	d := &device{file: file, s: settings{Spindown: 20, TrashDays: 30}, fan: ds212Fan}
	d.exec = func(name string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return run(ctx, "", name, args...)
	}
	if demo {
		d.exec = func(string, ...string) error { return nil }
	}
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	return d, json.Unmarshal(b, &d.s)
}

func (d *device) get() settings {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.s
}

func (d *device) change(f func(*settings)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	next := d.s
	f(&next)
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(d.file, b); err != nil {
		return err
	}
	d.s = next
	return nil
}

// apply setzt die Werte in der Hardware. Nach jedem Neustart nötig.
func (d *device) apply(s settings, devs []blockDev, nic string) error {
	value, ok := spindown[s.Spindown]
	if !ok {
		return errors.New("unbekannte Zeit für den Ruhezustand")
	}
	var errs []error
	for _, b := range devs {
		if !b.USB {
			errs = append(errs, d.exec("hdparm", "-q", "-S", strconv.Itoa(value), b.Dev))
		}
	}
	if nic != "" {
		mode := "d"
		if s.WOL {
			mode = "g"
		}
		// Kann der Anschluss kein Wake-on-LAN, ist Ausschalten kein Fehler.
		if err := d.exec("ethtool", "-s", nic, "wol", mode); s.WOL {
			errs = append(errs, err)
		}
	} else if s.WOL {
		errs = append(errs, errors.New("kein Netzwerkanschluss gefunden"))
	}
	return errors.Join(errs...)
}

// startFanTest dreht den Lüfter 8 Sekunden voll und 8 Sekunden leise auf.
func (d *device) startFanTest(demo bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.testing {
		return errors.New("der Test läuft schon")
	}
	if demo {
		d.asked = true
		return nil
	}
	if d.fan.read() == nil {
		return errors.New("kein Lüfter gefunden")
	}
	d.testing, d.asked = true, true
	go func() {
		if err := testFan(d.fan, 8, time.Second); err != nil {
			log.Printf("Lüftertest: %v", err)
		}
		d.mu.Lock()
		d.testing = false
		d.mu.Unlock()
	}()
	return nil
}

// testFan schreibt jede Sekunde neu, weil nas-luefter nebenher weiterregelt.
// Danach steht der Lüfter voll, bis nas-luefter ihn wieder übernimmt.
func testFan(fan fanDev, steps int, every time.Duration) (err error) {
	defer func() { err = errors.Join(err, fan.set(fanMax)) }()
	for _, level := range []int{fanMax, fanMin} {
		for range steps {
			if err := fan.set(level); err != nil {
				return err
			}
			time.Sleep(every)
		}
	}
	return nil
}

type netInfo struct{ Name, MAC, IP string }

// wired liefert den Netzwerkanschluss des Geräts, nicht lo oder virtuelle Karten.
func wired() netInfo {
	list, _ := net.Interfaces()
	for _, i := range list {
		if _, err := os.Stat("/sys/class/net/" + i.Name + "/device"); err != nil || len(i.HardwareAddr) == 0 {
			continue
		}
		n := netInfo{Name: i.Name, MAC: i.HardwareAddr.String()}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil {
				n.IP = ip.IP.String()
			}
		}
		return n
	}
	return netInfo{}
}

type fact struct{ Name, Value string }

func readFacts() []fact {
	var facts []fact
	for _, f := range []struct{ name, file string }{
		{"Gerät", "/proc/device-tree/model"},
		{"Debian", "/etc/debian_version"},
		{"Kernel", "/proc/sys/kernel/osrelease"},
	} {
		if b, err := os.ReadFile(f.file); err == nil {
			facts = append(facts, fact{f.name, strings.Trim(string(b), "\x00\n ")})
		}
	}
	return facts
}

type systemPage struct {
	settings
	Times    []int
	Net      netInfo
	Facts    []fact
	Fan      bool
	AskFan   bool
	CritTemp int
	HASeen   string
	Backup   backupView
	Checking checkView
}

func (a *app) systemPage(w http.ResponseWriter, r *http.Request) {
	p := systemPage{Times: []int{0, 10, 20, 60}, CritTemp: critTemp}
	p.Net, p.Facts, p.Fan = a.sys.Info()
	a.dev.mu.Lock()
	p.settings, p.AskFan = a.dev.s, a.dev.asked
	if !a.dev.haSeen.IsZero() {
		p.HASeen = a.dev.haSeen.Format("02.01. um 15:04")
	}
	a.dev.mu.Unlock()
	p.Backup, p.Checking = a.backupView(time.Now()), a.checker.view(time.Now())
	a.render(w, r, "system", "System", p)
}

func (a *app) saveSettings(w http.ResponseWriter, r *http.Request) {
	next := a.dev.get()
	minutes, err := strconv.Atoi(r.PostFormValue("ruhe"))
	if _, ok := spindown[minutes]; err != nil || !ok {
		back(w, r, url.URL{Path: "/system"}, "", errors.New("unbekannte Zeit für den Ruhezustand"))
		return
	}
	next.Spindown, next.WOL = minutes, r.PostFormValue("wol") == "ja"
	nic, _, _ := a.sys.Info()
	if err = a.dev.apply(next, blockDevs(), nic.Name); err == nil {
		err = a.dev.change(func(s *settings) { s.Spindown, s.WOL = next.Spindown, next.WOL })
	}
	back(w, r, url.URL{Path: "/system"}, "Einstellungen gespeichert.", err)
}

func (a *app) fanTest(w http.ResponseWriter, r *http.Request) {
	err := a.dev.startFanTest(a.demo)
	if err != nil {
		back(w, r, url.URL{Path: "/system"}, "", err)
		return
	}
	http.Redirect(w, r, "/system#luefter", http.StatusSeeOther)
}

func (a *app) fanAnswer(w http.ResponseWriter, r *http.Request) {
	answer := r.PostFormValue("antwort")
	to := url.URL{Path: "/system"}
	if !slices.Contains([]string{"ja", "nein"}, answer) {
		back(w, r, to, "", errors.New("unbekannte Antwort"))
		return
	}
	err := a.dev.change(func(s *settings) {
		s.FanResult, s.FanDate = answer, time.Now().Format("02.01.2006")
	})
	if err == nil {
		a.dev.mu.Lock()
		a.dev.asked = false
		a.dev.mu.Unlock()
	}
	back(w, r, to, "Ergebnis des Lüftertests gespeichert.", err)
}

// problems nennt alles, worum man sich kümmern muss. Leer heißt: alles in Ordnung.
func problems(o overview, s settings) []string {
	var list []string
	for _, d := range o.Drives {
		if d.Status == "FEHLER" {
			list = append(list, d.Place()+" meldet einen Fehler. Daten sichern und Platte tauschen.")
		} else if d.BadSectors > 0 {
			list = append(list, fmt.Sprintf("%s hat %d defekte Sektoren. Sicherung prüfen.", d.Place(), d.BadSectors))
		}
		if d.Status == "unbekannt" && !d.USB {
			list = append(list, "Der Zustand von "+d.Place()+" ist nicht lesbar.")
		}
		if d.Hot() {
			list = append(list, fmt.Sprintf("%s ist mit %d °C zu warm. Ab %d °C schaltet das NAS ab.", d.Place(), d.Temp, critTemp))
		}
	}
	for _, r := range o.Raids {
		if p := r.problem(); p != "" && !slices.Contains(list, p) {
			list = append(list, p)
		}
	}
	if len(o.Drives) == 0 {
		list = append(list, "Keine Festplatte gefunden.")
	}
	if o.Disk.Percent() >= 90 {
		list = append(list, fmt.Sprintf("Der Speicher ist zu %d %% voll.", o.Disk.Percent()))
	}
	switch {
	case o.Fan == nil:
		list = append(list, "Kein Lüfter gefunden. Das NAS wird nicht gekühlt.")
	case !o.FanService:
		list = append(list, "Die Lüfterregelung läuft nicht.")
	case s.FanResult == "nein":
		list = append(list, "Der Lüfter hat beim Test nicht reagiert.")
	}
	return list
}
