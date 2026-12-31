package main

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestParseBlock(t *testing.T) {
	for target, want := range map[string]blockDev{
		// Am Gerät abgelesen, der zweite Schacht mit ata6.
		"/sys/devices/platform/ocp@f1000000/f1080000.sata/ata5/host4/target4:0:0/4:0:0:0/block/sda":                                     {Bay: 1},
		"/sys/devices/platform/ocp@f1000000/f1080000.sata/ata6/host5/target5:0:0/5:0:0:0/block/sdb":                                     {Bay: 2},
		"/sys/devices/platform/mbus@f1000000/pci0000:00/0000:00:01.0/0000:01:00.0/ata1/host0/target0:0:0/0:0:0:0/block/sdc":             {},
		"/sys/devices/platform/mbus@f1000000/pci0000:00/0000:00:02.0/0000:02:00.0/usb3/3-1/3-1:1.0/host7/target7:0:0/7:0:0:0/block/sdd": {USB: true},
		"": {},
	} {
		port := func(ata string) string { return map[string]string{"ata1": "1", "ata5": "1", "ata6": "2"}[ata] }
		if got := parseBlock("", target, port); got != want {
			t.Errorf("%s: %+v", target, got)
		}
	}
}

func TestProblems(t *testing.T) {
	ok := demoSystem{}.Overview()
	if p := problems(ok, settings{}); len(p) != 0 {
		t.Errorf("gesundes NAS meldet %v", p)
	}
	if p := problems(ok, settings{FanResult: "nein"}); len(p) != 1 {
		t.Errorf("toter Lüfter: %v", p)
	}
	if p := problems(demoSystem{}.trouble(), settings{}); len(p) != 3 {
		t.Errorf("Störung: %v", p)
	}
	ok.Drives[0].Status = "unbekannt"
	if p := problems(ok, settings{}); len(p) != 1 {
		t.Errorf("Platte nicht lesbar: %v", p)
	}
	if p := problems(overview{}, settings{}); len(p) != 2 {
		t.Errorf("ohne Platte und Lüfter: %v", p)
	}
}

func TestSettings(t *testing.T) {
	a, h, c, _ := setup(t)
	var calls []string
	a.dev.exec = func(name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	devs := []blockDev{{Dev: "/dev/sda", Bay: 1}, {Dev: "/dev/sdc", USB: true}}
	if err := a.dev.apply(settings{Spindown: 20, WOL: true}, devs, "eth0"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, "|"); got != "hdparm -q -S 240 /dev/sda|ethtool -s eth0 wol g" {
		t.Errorf("Befehle: %s", got)
	}
	ok := a.dev.exec
	a.dev.exec = func(name string, args ...string) error {
		if name == "ethtool" {
			return os.ErrInvalid
		}
		return nil
	}
	if a.dev.apply(settings{Spindown: 20}, devs, "eth0") != nil || a.dev.apply(settings{WOL: true}, devs, "eth0") == nil {
		t.Error("Wake-on-LAN-Fehler falsch behandelt")
	}
	a.dev.exec = ok
	if loc := post(h, c, "/einstellungen", url.Values{"ruhe": {"7"}}); !strings.Contains(loc, "fehler=") {
		t.Error("unbekannte Zeit angenommen")
	}
	post(h, c, "/einstellungen", url.Values{"ruhe": {"60"}, "wol": {"ja"}})
	post(h, c, "/luefter/antwort", url.Values{"antwort": {"nein"}})
	again, err := newDevice(a.dev.file, true)
	if err != nil || again.s.Spindown != 60 || !again.s.WOL || again.s.FanResult != "nein" {
		t.Errorf("nicht gespeichert: %+v %v", again.s, err)
	}
	if w := do(h, nil, "POST", "/luefter/test", "", nil); w.Header().Get("Location") != "/login" {
		t.Error("Lüftertest ohne Login")
	}
}

func TestFanTestEndsFull(t *testing.T) {
	fan := fakeFan(t)
	if err := testFan(fan, 1, 0); err != nil {
		t.Fatal(err)
	}
	if f := fan.read(); f == nil || f.Level != fanMax {
		t.Errorf("Lüfter nach dem Test: %+v", f)
	}
}

func TestSmartAge(t *testing.T) {
	d := parseSmart("/dev/sda", []byte(`{"power_on_time":{"hours":17532},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":3}},{"id":9,"raw":{"value":99}},{"id":197,"raw":{"value":1}}]}}`))
	if d.BadSectors != 4 || d.Age() != "2,0 Jahre in Betrieb" {
		t.Errorf("%+v %s", d, d.Age())
	}
}
