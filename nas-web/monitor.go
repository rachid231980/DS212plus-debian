// Verlauf und Ereignisse für das Kontrollzentrum. Alles bleibt im Arbeitsspeicher, damit das Mitschreiben keine Platte weckt.
// Nur beim Beenden kommt es auf die Platte, die ist dann ohnehin wach. Nach einem Stromausfall beginnt der Verlauf neu.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tick       = 10 * time.Second
	diskEvery  = 6  // Ticks: jede Minute
	storeEvery = 30 // Ticks: alle 5 Minuten
	span       = 24 * time.Hour
	chartW     = 1000
	chartH     = 200
)

type sample struct {
	At       time.Time
	Temp     [bays]int // 0 = schläft oder unbekannt
	CPU, Net float64
}

type event struct {
	At   time.Time
	Text string
}

type monitor struct {
	mu       sync.Mutex
	ready    bool
	last     overview
	cpu, net float64 // Prozent, MB/s
	hist     []sample
	events   []event
}

func (m *monitor) note(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := len(m.events); n > 0 && m.events[n-1].Text == text {
		m.events = m.events[:n-1] // sonst verdrängen Fehlversuche bei der Anmeldung alles andere
	}
	m.events = append(m.events, event{time.Now(), text})
	m.events = m.events[max(0, len(m.events)-8):]
}

// setDisks übernimmt neue Messwerte und merkt sich, was sich geändert hat.
func (m *monitor) setDisks(o overview) {
	m.mu.Lock()
	old, had := m.last, m.ready
	m.last, m.ready = o, true
	m.mu.Unlock()
	if !had {
		return
	}
	for _, d := range o.Drives {
		i := slices.IndexFunc(old.Drives, func(x drive) bool { return x.Device == d.Device })
		switch {
		case i < 0:
			m.note(d.Place() + " angeschlossen")
		case d.Asleep != old.Drives[i].Asleep && d.Asleep:
			m.note(d.Place() + " schläft")
		case d.Asleep != old.Drives[i].Asleep:
			m.note(d.Place() + " aufgewacht")
		case d.Status == "FEHLER" && old.Drives[i].Status != "FEHLER":
			m.note(d.Place() + " meldet einen Fehler")
		}
	}
}

func (m *monitor) store(s sample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.last.Drives {
		if d.Bay > 0 {
			s.Temp[d.Bay-1] = d.Temp
		}
	}
	m.hist = append(m.hist, s)
	m.hist = slices.DeleteFunc(m.hist, func(x sample) bool { return s.At.Sub(x.At) > span })
}

type monitorFile struct {
	Hist   []sample `json:"verlauf"`
	Events []event  `json:"ereignisse"`
}

func (m *monitor) save(file string) error {
	m.mu.Lock()
	b, err := json.Marshal(monitorFile{m.hist, m.events})
	m.mu.Unlock()
	if err != nil {
		return err
	}
	return writeAtomic(file, b)
}

// load holt den Verlauf von vor dem Neustart. Fehlt er oder ist er unlesbar, beginnt er eben neu.
func (m *monitor) load(file string, now time.Time) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var old monitorFile
	if err == nil {
		err = json.Unmarshal(b, &old)
	}
	if err != nil {
		log.Printf("Verlauf: %v", err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hist = slices.DeleteFunc(old.Hist, func(s sample) bool { return s.At.After(now) || now.Sub(s.At) > span })
	m.events = slices.DeleteFunc(old.Events, func(e event) bool { return e.At.After(now) })
}

func parseCPU(stat string) (busy, total float64) {
	line, _, _ := strings.Cut(stat, "\n")
	for i, f := range strings.Fields(line) {
		if i == 0 || i > 8 {
			continue
		}
		n, _ := strconv.ParseFloat(f, 64)
		total += n
		if i != 4 && i != 5 { // idle und iowait
			busy += n
		}
	}
	return busy, total
}

func parseNet(dev, nic string) float64 {
	for _, line := range strings.Split(dev, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		f := strings.Fields(rest)
		if ok && strings.TrimSpace(name) == nic && len(f) > 8 {
			in, _ := strconv.ParseFloat(f[0], 64)
			out, _ := strconv.ParseFloat(f[8], 64)
			return in + out
		}
	}
	return 0
}

func (m *monitor) run(sys system) {
	nic := wired().Name
	var busy0, total0, bytes0, sumCPU, sumNet float64
	before := time.Now()
	for n := 0; ; n++ {
		if n%diskEvery == 0 {
			m.setDisks(sys.Overview())
		}
		stat, _ := os.ReadFile("/proc/stat")
		dev, _ := os.ReadFile("/proc/net/dev")
		busy, total := parseCPU(string(stat))
		bytes, now := parseNet(string(dev), nic), time.Now()
		if n > 0 {
			var cpu, net float64
			if total > total0 {
				cpu = 100 * (busy - busy0) / (total - total0)
			}
			if sec := now.Sub(before).Seconds(); bytes >= bytes0 && sec > 0 {
				net = (bytes - bytes0) / sec / 1e6
			}
			sumCPU, sumNet = sumCPU+cpu, sumNet+net
			m.mu.Lock()
			m.cpu, m.net = cpu, net
			m.mu.Unlock()
			if n%storeEvery == 0 {
				m.store(sample{At: now, CPU: sumCPU / storeEvery, Net: sumNet / storeEvery})
				sumCPU, sumNet = 0, 0
			}
		}
		busy0, total0, bytes0, before = busy, total, bytes, now
		time.Sleep(tick)
	}
}

// reach ist die Breite der Zeitachse. Kurz nach dem ersten Start wäre der Verlauf auf 24 Stunden nur ein Punkt am Rand.
func reach(hist []sample, now time.Time) time.Duration {
	if len(hist) > 0 {
		for _, h := range []time.Duration{1, 2, 4, 8, 12} {
			if now.Sub(hist[0].At) <= h*time.Hour {
				return h * time.Hour
			}
		}
	}
	return span
}

func hours(d time.Duration) string {
	if d <= time.Hour {
		return fmt.Sprintf("%.0f Min.", d.Minutes())
	}
	return fmt.Sprintf("%.0f Std.", d.Hours())
}

// line rechnet Werte in Linienzüge um. Wo das NAS aus war, bricht die Linie ab, mit gaps auch bei Null (Platte schläft).
func line(hist []sample, now time.Time, wide time.Duration, low, high float64, gaps bool, value func(sample) float64) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		}
	}
	for i, s := range hist {
		if i > 0 && s.At.Sub(hist[i-1].At) > 3*storeEvery*tick {
			flush()
		}
		v := value(s)
		if gaps && v == 0 {
			flush()
			continue
		}
		x := chartW * (1 - now.Sub(s.At).Seconds()/wide.Seconds())
		y := chartH * (1 - (min(max(v, low), high)-low)/(high-low))
		fmt.Fprintf(&cur, "%.0f,%.1f ", x, y)
	}
	flush()
	return out
}

type tempLine struct {
	Bay   int
	Now   string
	Lines []string
}

type controlPage struct {
	overview
	Temps            []tempLine
	CPU, Net         string
	CPULine, NetLine []string
	NetMax           string
	Wide, Half       string // Zeitachse: ganze und halbe Breite
	Enough           bool   // genug Werte für einen Verlauf
	Events           []event
	FanResult, At    string
	Problems         []string
	FullY            string // Höhe der Marke "Lüfter voll"
	Stores           []storeView
}

func comma(f float64, digits int) string {
	return strings.Replace(strconv.FormatFloat(f, 'f', digits, 64), ".", ",", 1)
}

func (a *app) control(w http.ResponseWriter, r *http.Request) {
	m := a.mon
	o, _ := a.current(r)
	now := time.Now()
	m.mu.Lock()
	hist, events := slices.Clone(m.hist), slices.Clone(m.events)
	p := controlPage{overview: o, CPU: comma(m.cpu, 0), Net: comma(m.net, 1), At: now.Format("15:04"), Enough: len(hist) > 2}
	m.mu.Unlock()
	slices.Reverse(events)
	p.Events, p.FanResult = events, a.dev.get().FanResult
	p.Problems, p.Stores = a.status(r).Problems, a.stores.views()
	wide := reach(hist, now)
	p.Wide, p.Half = hours(wide), hours(wide/2)
	p.FullY = fmt.Sprintf("%.1f", chartH*(1-float64(49-20)/(critTemp-20)))
	for _, d := range o.Drives {
		if d.Bay == 0 {
			continue
		}
		t := tempLine{Bay: d.Bay, Now: "schläft"}
		if d.Temp > 0 {
			t.Now = fmt.Sprintf("%d °C", d.Temp)
		} else if !d.Asleep {
			t.Now = "unbekannt"
		}
		t.Lines = line(hist, now, wide, 20, critTemp, true, func(s sample) float64 { return float64(s.Temp[d.Bay-1]) })
		p.Temps = append(p.Temps, t)
	}
	top := 1.0
	for _, s := range hist {
		top = max(top, s.Net)
	}
	p.NetMax = comma(top, 0)
	p.CPULine = line(hist, now, wide, 0, 100, false, func(s sample) float64 { return s.CPU })
	p.NetLine = line(hist, now, wide, 0, top, false, func(s sample) float64 { return s.Net })
	a.render(w, r, "control", "Kontrollzentrum", p)
}

// demoMonitor füllt den Verlauf mit erfundenen Werten.
func demoMonitor() *monitor {
	m := &monitor{ready: true, last: demoSystem{}.Overview(), cpu: 12, net: 24.3}
	now := time.Now()
	for i := range 288 {
		t := float64(i) / 288
		s := sample{At: now.Add(-span + time.Duration(i+1)*5*time.Minute)}
		s.Temp = [bays]int{int(32 + 3*math.Sin(t*9)), int(35 + 4*math.Sin(t*7+1))}
		if i > 60 && i < 110 {
			s.Temp[0] = 0 // Platte 1 schläft
		}
		s.CPU = 8 + 5*math.Abs(math.Sin(t*23))
		if i > 200 && i < 232 {
			s.CPU, s.Net = 46+6*math.Sin(float64(i)), 38+5*math.Sin(float64(i)*2)
		} else if i > 275 {
			s.Net = 24
		}
		m.hist = append(m.hist, s)
	}
	m.events = []event{{now.Add(-15 * time.Hour), "Platte 1 aufgewacht"}, {now.Add(-6 * time.Hour), "48 Dateien nach „Fotos“ hochgeladen"}}
	return m
}
