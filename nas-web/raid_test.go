package main

import (
	"strings"
	"testing"
)

func TestRaid(t *testing.T) {
	const disks = "      976630464 blocks super 1.2 "
	for _, c := range []struct{ in, text, problem string }{
		{"md0 : active raid1 sdb1[1] sda1[0]\n" + disks + "[2/2] [UU]\n      bitmap: 0/8 pages [0KB], 65536KB chunk\n", "in Ordnung", ""},
		{"md0 : active raid1 sdb1[1](F) sda1[0]\n" + disks + "[2/1] [U_]\n", "nur 1 von 2 Platten", "Daten sichern"},
		{"md0 : active raid1 sdb1[2] sda1[0]\n" + disks + "[2/1] [U_]\n      [==>....]  recovery = 12.6% (1/9) finish=127.5min speed=1K/sec\n", "wird wiederhergestellt, 12 %", "wiederhergestellt"},
		{"md125 : active raid1 loop1p3[2] loop0p3[0]\n" + disks + "[2/1] [U_]\n      \tresync=DELAYED\n      bitmap: 15/15 pages [60KB], 65536KB chunk\n", "wird wiederhergestellt", "wiederhergestellt"},
		{"md0 : active (auto-read-only) raid1 sdb1[1] sda1[0]\n" + disks + "[2/2] [UU]\n      \tresync=PENDING\n", "wird abgeglichen", ""},
		{"md0 : active raid1 sdb1[1] sda1[0]\n" + disks + "[2/2] [UU]\n      [>....]  check =  3.0% (1/9)\n", "in Ordnung, wird geprüft, 3 %", ""},
		{"md127 : inactive sda1[0](S)\n      976630464 blocks super 1.2\n", "läuft nicht", "nicht erreichbar"},
		{"md0 : active raid0 sdb1[1] sda1[0]\n      976630464 blocks super 1.2 512k chunks\n", "in Ordnung", ""},
	} {
		list := parseMdstat("Personalities : [raid1]\n" + c.in + "\nunused devices: <none>\n")
		if len(list) != 1 {
			t.Fatalf("%q: %+v", c.in, list)
		}
		r := list[0]
		if r.Text() != c.text || (c.problem == "") != (r.problem() == "") || !strings.Contains(r.problem(), c.problem) || r.Bad() != (c.problem != "") {
			t.Errorf("%q: %q %q", c.in, r.Text(), r.problem())
		}
	}
	if len(parseMdstat("")) != 0 || len(parseMdstat("Personalities : \nunused devices: <none>\n")) != 0 {
		t.Error("Verbund gefunden, wo keiner ist")
	}
	three := []raid{{Name: "md125", Level: "1", Want: 2, Have: 1, Active: true}, {Name: "md126", Level: "1", Want: 2, Have: 1, Active: true}, {Name: "md127", Level: "1", Want: 2, Have: 2, Active: true}}
	nameRaid(three, "md125", "daten")
	nameRaid(three, "md126", "system")
	nameRaid(three, "md127", "fremd")
	if three[0].Name != "Daten" || three[1].Name != "System" || three[2].Name != "md127" {
		t.Errorf("Namen: %+v", three)
	}
	if list := strings.Join(problems(overview{Raids: three}, settings{}), "\n"); strings.Count(list, "unvollständig") != 1 {
		t.Errorf("eine fehlende Platte soll genau einmal gemeldet werden: %q", list)
	}
	o := demoSystem{}.Overview()
	if len(problems(o, settings{})) != 0 {
		t.Error("Demo meldet ohne Störung ein Problem")
	}
	if list := strings.Join(problems(demoSystem{}.trouble(), settings{}), " "); !strings.Contains(list, "nur 1 von 2 Platten") {
		t.Errorf("ausgefallener Spiegel nicht gemeldet: %s", list)
	}
}
