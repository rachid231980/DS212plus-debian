package main

import (
	"slices"
	"testing"
	"time"
)

func TestIdleDisks(t *testing.T) {
	// Zeile aus Linux 6.1: 17 Felder
	if c := parseIOCount("   1234   5 6789 10 42 11 12 13 0 14 15 0 0 0 0 7 8\n"); c != "1234 42" {
		t.Errorf("Zähler: %q", c)
	}
	start := time.Now()
	seen, count := map[string]diskIdle{}, map[string]string{"/dev/sda": "1 1", "/dev/sdb": "5 5", "/dev/sdc": "9 9"}
	drives := []drive{{Device: "/dev/sda"}, {Device: "/dev/sdb"}, {Device: "/dev/sdc", USB: true}}
	at := func(min int) []string {
		return idleDisks(seen, drives, 20, start.Add(time.Duration(min)*time.Minute), func(d string) string { return count[d] })
	}
	if l := at(0); len(l) != 0 {
		t.Errorf("sofort: %v", l)
	}
	count["/dev/sdb"] = "5 6" // jemand schreibt
	if l := at(10); len(l) != 0 {
		t.Errorf("nach 10 Minuten: %v", l)
	}
	if l := at(20); !slices.Equal(l, []string{"/dev/sda"}) {
		t.Errorf("nach 20 Minuten: %v", l)
	}
	drives[0].Asleep = true
	if l := at(30); !slices.Equal(l, []string{"/dev/sdb"}) {
		t.Errorf("nach 30 Minuten: %v", l)
	}
	if l := at(90); slices.Contains(l, "/dev/sda") || slices.Contains(l, "/dev/sdc") {
		t.Errorf("schlafende oder USB-Platte: %v", l)
	}
	delete(count, "/dev/sdb") // nicht lesbar
	if l := at(200); len(l) != 0 {
		t.Errorf("ohne Zähler: %v", l)
	}
	if l := idleDisks(map[string]diskIdle{"/dev/sda": {"1 1", start}}, []drive{{Device: "/dev/sda"}}, 0, start.Add(99*time.Hour), func(string) string { return "1 1" }); len(l) != 0 {
		t.Errorf("Ruhezustand aus: %v", l)
	}
}

// Ein Plattenfehler darf nicht verschwinden, sobald die Platte schläft. Sonst meldet Home Assistant ihn bei jedem Aufwachen neu.
func TestSleepKeepsProblem(t *testing.T) {
	s := &realSystem{}
	bad := s.remember(drive{Device: "/dev/sda", Model: "WD", Status: "FEHLER", Temp: 40, Hours: 100, BadSectors: 3, Bay: 1})
	asleep := s.remember(drive{Device: "/dev/sda", Status: "schläft", Asleep: true, Bay: 1})
	if asleep.Status != "FEHLER" || asleep.BadSectors != 3 || asleep.Hours != 100 || asleep.Model != "WD" || asleep.Temp != 0 || !asleep.Asleep {
		t.Errorf("schlafend: %+v", asleep)
	}
	o := demoSystem{}.Overview()
	o.Drives = []drive{bad}
	before := problems(o, settings{})
	o.Drives = []drive{asleep}
	if after := problems(o, settings{}); len(before) != 1 || !slices.Equal(before, after) {
		t.Errorf("vorher %v, nachher %v", before, after)
	}
	s.remember(drive{Device: "/dev/sda", Status: "in Ordnung", Temp: 30})
	if d := s.remember(drive{Device: "/dev/sda", Status: "schläft", Asleep: true}); d.Status != "schläft" || d.BadSectors != 0 {
		t.Errorf("gesunde Platte: %+v", d)
	}
}
