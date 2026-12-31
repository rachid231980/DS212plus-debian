package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type usage struct {
	Total, Used uint64
}

func (u usage) Free() uint64 { return u.Total - min(u.Used, u.Total) }

func (u usage) Percent() int {
	if u.Total == 0 {
		return 0
	}
	return int(u.Used * 100 / u.Total)
}

type drive struct {
	Device, Model, Status string
	Temp                  int // 0 = unbekannt
	Asleep                bool
	Bay                   int // 0 = kein Schacht
	USB                   bool
	Hours, BadSectors     int
}

func (d drive) Place() string {
	switch {
	case d.Bay > 0:
		return fmt.Sprintf("Platte %d", d.Bay)
	case d.USB:
		return "USB-Platte"
	}
	return d.Device
}

// Hot: wärmer als der Bereich, den der Lüfter regeln kann.
func (d drive) Hot() bool { return d.Temp > 48 }

func (d drive) Age() string {
	if d.Hours == 0 {
		return ""
	}
	return strings.Replace(fmt.Sprintf("%.1f Jahre in Betrieb", float64(d.Hours)/8766), ".", ",", 1)
}

type overview struct {
	Disk, RAM usage
	Uptime    string
	Drives    []drive
	Raids     []raid
	Fan       *fanState
	// FanService: nas-luefter läuft
	FanService bool
}

// Warmest ist die höchste bekannte Temperatur, 0 = unbekannt.
func (o overview) Warmest() int {
	t := 0
	for _, d := range o.Drives {
		t = max(t, d.Temp)
	}
	return t
}

type system interface {
	Overview() overview
	Power(action string) error
	Info() (netInfo, []fact, bool)
}

type demoSystem struct{}

func (demoSystem) Overview() overview {
	return overview{
		Disk:   usage{Total: 2000 << 30, Used: 782 << 30},
		RAM:    usage{Total: 512 << 20, Used: 118 << 20},
		Uptime: "3 Tage, 4 Stunden",
		Fan:    &fanState{Level: 2, Max: fanMax}, FanService: true,
		Raids: []raid{{Name: "md0", Level: "1", Want: 2, Have: 2, Active: true}},
		Drives: []drive{
			{Device: "/dev/sda", Model: "Beispielplatte 2 TB", Status: "in Ordnung", Temp: 34, Bay: 1, Hours: 21400},
			{Device: "/dev/sdb", Model: "Beispielplatte 1 TB", Status: "in Ordnung", Temp: 37, Bay: 2, Hours: 38900},
			{Device: "/dev/sdc", Model: "Beispiel-Sicherungsplatte", Status: "unbekannt", USB: true},
		},
	}
}

func (demoSystem) Power(string) error { return nil }

func (demoSystem) Info() (netInfo, []fact, bool) {
	return netInfo{Name: "eth0", MAC: "02:00:00:00:00:01", IP: "192.168.1.50"},
		[]fact{{"Gerät", "Synology DS212+ (Beispiel)"}, {"Debian", "12"}, {"Kernel", "6.1 (Beispiel)"}}, true
}

// trouble zeigt in der Demo, wie eine Störung aussieht.
func (s demoSystem) trouble() overview {
	o := s.Overview()
	o.Drives[1].Status, o.Drives[1].Temp, o.Drives[1].BadSectors = "FEHLER", 52, 24
	o.Fan.Level = fanMax
	o.Raids[0].Have = 1
	return o
}

type realSystem struct {
	dataDir string
	awake   map[string]drive // letzter Stand im wachen Zustand, nur der Monitor schreibt ihn
}

// remember ergänzt bei einer schlafenden Platte, was zuletzt bekannt war. Ein Fehler bleibt ein Fehler.
func (s *realSystem) remember(d drive) drive {
	if !d.Asleep {
		if s.awake == nil {
			s.awake = map[string]drive{}
		}
		s.awake[d.Device] = d
		return d
	}
	old := s.awake[d.Device]
	d.Hours, d.BadSectors = old.Hours, old.BadSectors
	if old.Model != "" {
		d.Model = old.Model
	}
	if old.Status == "FEHLER" {
		d.Status = old.Status
	}
	return d
}

func (*realSystem) Info() (netInfo, []fact, bool) {
	return wired(), readFacts(), ds212Fan.read() != nil
}

func (s *realSystem) Overview() overview {
	o := overview{Disk: diskUsage(s.dataDir), RAM: memUsage(), Uptime: "unbekannt", Raids: readRaid()}
	o.Fan = ds212Fan.read()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o.FanService = run(ctx, "", "systemctl", "is-active", "--quiet", "nas-luefter") == nil
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		sec, _ := strconv.ParseFloat(strings.Fields(string(b) + " 0")[0], 64)
		h := int(sec) / 3600
		o.Uptime = fmt.Sprintf("%d Tage, %d Stunden", h/24, h%24)
	}
	for _, b := range blockDevs() {
		if noMedium(b.Dev) {
			continue
		}
		d := smart(b.Dev)
		d.Bay, d.USB = b.Bay, b.USB
		if d.Model == "" { // schlafende Platten nennen ihren Namen nicht
			m, _ := os.ReadFile("/sys/block/" + filepath.Base(b.Dev) + "/device/model")
			d.Model = strings.TrimSpace(string(m))
		}
		o.Drives = append(o.Drives, s.remember(d))
	}
	return o
}

func memUsage() usage {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return usage{}
	}
	return parseMeminfo(string(b))
}

func parseMeminfo(s string) usage {
	kb := map[string]uint64{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			n, _ := strconv.ParseUint(f[1], 10, 64)
			kb[strings.TrimSuffix(f[0], ":")] = n
		}
	}
	total, free := kb["MemTotal"]<<10, kb["MemAvailable"]<<10
	if free > total {
		return usage{}
	}
	return usage{Total: total, Used: total - free}
}

func smart(dev string) drive {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// smartctl meldet auch bei Warnungen einen Fehlercode, die Ausgabe zählt.
	// -n standby: schlafende Platten nicht aufwecken.
	out, _ := exec.CommandContext(ctx, "smartctl", "--json", "-n", "standby", "-i", "-H", "-A", dev).Output()
	return parseSmart(dev, out)
}

func parseSmart(dev string, out []byte) drive {
	var r struct {
		Smartctl struct {
			Messages []struct {
				Text string `json:"string"`
			} `json:"messages"`
		} `json:"smartctl"`
		Model  string `json:"model_name"`
		Status *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temp struct {
			Current int `json:"current"`
		} `json:"temperature"`
		PowerOn struct {
			Hours int `json:"hours"`
		} `json:"power_on_time"`
		Attrs struct {
			Table []struct {
				ID  int `json:"id"`
				Raw struct {
					Value int64 `json:"value"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
	}
	d := drive{Device: dev, Status: "unbekannt"}
	if json.Unmarshal(out, &r) != nil {
		return d
	}
	for _, m := range r.Smartctl.Messages {
		if strings.Contains(m.Text, "STANDBY") || strings.Contains(m.Text, "SLEEP") {
			d.Status, d.Asleep = "schläft", true
		}
	}
	d.Model, d.Temp, d.Hours = r.Model, r.Temp.Current, r.PowerOn.Hours
	for _, at := range r.Attrs.Table {
		if at.ID == 5 || at.ID == 197 { // ersetzte und wartende Sektoren
			d.BadSectors += int(at.Raw.Value)
		}
	}
	if r.Status != nil {
		d.Status = "FEHLER"
		if r.Status.Passed {
			d.Status = "in Ordnung"
		}
	}
	return d
}

func (*realSystem) Power(action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ds212Fan.send(powerBlink) // nur Anzeige, ein Fehler hält das Ausschalten nicht auf
	return run(ctx, "", "systemctl", action)
}

// run startet ein Programm ohne Shell und gibt dessen Fehlertext zurück.
func run(ctx context.Context, stdin, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (a *app) power(w http.ResponseWriter, r *http.Request) {
	action := r.PostFormValue("aktion")
	msg := map[string]string{"reboot": "Das NAS startet neu.", "poweroff": "Das NAS fährt herunter."}[action]
	var err error
	switch {
	case msg == "":
		err = errors.New("unbekannte Aktion")
	case r.PostFormValue("sicher") != "ja":
		err = errors.New("bitte zuerst bestätigen")
	default:
		err = a.sys.Power(action)
	}
	back(w, r, url.URL{Path: "/system"}, msg, err)
}

// current liefert die letzten Messwerte, ohne auf die Platten zu warten.
func (a *app) current(r *http.Request) (o overview, ready bool) {
	if a.demo && r.URL.Query().Has("stoerung") {
		return demoSystem{}.trouble(), true
	}
	a.mon.mu.Lock()
	defer a.mon.mu.Unlock()
	return a.mon.last, a.mon.ready
}

// status ist die Zeile, die auf jeder Seite steht.
type status struct {
	Ready    bool
	Problems []string
	Free     uint64
	Warmest  int
}

func (a *app) status(r *http.Request) status {
	o, ready := a.current(r)
	s := status{Ready: ready, Free: o.Disk.Free(), Warmest: o.Warmest()}
	if ready {
		s.Problems = append(problems(o, a.dev.get()), a.stores.problems(time.Now())...)
		s.Problems = append(s.Problems, backupProblems(a.dev.get(), time.Now())...)
		s.Problems = append(s.Problems, checkProblems(a.dev.get().Check)...)
		s.Problems = append(s.Problems, a.gate.problems(time.Now())...)
	}
	return s
}
