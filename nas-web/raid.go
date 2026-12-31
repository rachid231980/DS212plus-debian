// Zustand des Festplatten-Spiegels (RAID) aus /proc/mdstat. Das Lesen weckt keine Platte.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type raid struct {
	Name, Level string
	Want, Have  int    // Platten im Verbund, davon arbeitend; 0 = Art ohne Schutz
	Active      bool   // läuft überhaupt
	Doing       string // recovery, resync, check oder leer
	Percent     string
}

var (
	raidHead  = regexp.MustCompile(`^(md\S+) : (active|inactive)(?: \([^)]*\))*(?: (raid\d+|linear))?`)
	raidDisks = regexp.MustCompile(`\[(\d+)/(\d+)\]`)
	raidDoing = regexp.MustCompile(`(recovery|resync|check|repair|reshape)\s*=\s*([\d.]+%|DELAYED|PENDING)`)
)

func parseMdstat(s string) []raid {
	var list []raid
	for _, line := range strings.Split(s, "\n") {
		if m := raidHead.FindStringSubmatch(line); m != nil {
			list = append(list, raid{Name: m[1], Level: strings.TrimPrefix(m[3], "raid"), Active: m[2] == "active"})
			continue
		}
		if len(list) == 0 || !strings.HasPrefix(line, " ") {
			continue
		}
		r := &list[len(list)-1]
		if m := raidDisks.FindStringSubmatch(line); m != nil {
			r.Want, _ = strconv.Atoi(m[1])
			r.Have, _ = strconv.Atoi(m[2])
		}
		if m := raidDoing.FindStringSubmatch(line); m != nil {
			r.Doing = m[1]
			if strings.HasSuffix(m[2], "%") {
				whole, _, _ := strings.Cut(m[2], ".")
				r.Percent = strings.TrimSuffix(whole, "%") + " %"
			}
		}
	}
	return list
}

func readRaid() []raid {
	b, _ := os.ReadFile("/proc/mdstat")
	list := parseMdstat(string(b))
	links, _ := filepath.Glob("/dev/md/*")
	for _, l := range links {
		if to, err := os.Readlink(l); err == nil {
			nameRaid(list, filepath.Base(to), filepath.Base(l))
		}
	}
	return list
}

// nameRaid ersetzt md125 durch den Namen, den der Spiegel beim Umzug auf die Platten bekommen hat.
func nameRaid(list []raid, dev, name string) {
	show := map[string]string{"start": "Startbereich", "system": "System", "daten": "Daten"}[name]
	for i := range list {
		if show != "" && list[i].Name == dev {
			list[i].Name = show
		}
	}
}

func (r raid) Title() string {
	if r.Level == "1" {
		return "Spiegel (RAID 1)"
	}
	return strings.TrimSpace("RAID " + r.Level)
}

func (r raid) Bad() bool { return !r.Active || r.Have < r.Want }

func (r raid) Text() string {
	progress := ""
	if r.Percent != "" {
		progress = ", " + r.Percent
	}
	switch {
	case !r.Active:
		return "läuft nicht"
	case r.Have < r.Want && r.Doing != "": // wartende Bereiche meldet Linux als resync=DELAYED
		return "wird wiederhergestellt" + progress
	case r.Have < r.Want:
		return fmt.Sprintf("nur %d von %d Platten", r.Have, r.Want)
	case r.Doing == "check":
		return "in Ordnung, wird geprüft" + progress
	case r.Doing != "":
		return "wird abgeglichen" + progress
	}
	return "in Ordnung"
}

// problem beschreibt, was zu tun ist. Leer heißt: alles in Ordnung.
func (r raid) problem() string {
	switch {
	case !r.Active:
		return r.Title() + " läuft nicht. Die Daten sind nicht erreichbar."
	case r.Have < r.Want && r.Doing != "":
		return r.Title() + " wird wiederhergestellt. Bis dahin schützt er nicht vor einem Plattenausfall."
	case r.Have < r.Want:
		verb := "arbeiten"
		if r.Have == 1 {
			verb = "arbeitet"
		}
		return fmt.Sprintf("%s ist unvollständig, nur %d von %d Platten %s. Daten sichern und die fehlende Platte ersetzen.", r.Title(), r.Have, r.Want, verb)
	}
	return ""
}
