package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestForeign(t *testing.T) {
	me, dir := os.Getuid(), t.TempDir()
	for _, c := range []struct {
		mode os.FileMode
		uid  int
		dir  bool
		want bool
	}{
		{0o644, me, false, false}, {0o600, me, false, true}, {0o444, me, false, true}, {0o666, me + 1, false, false}, {0o664, me + 1, false, true},
		{0o755, me, true, false}, {0o700, me, true, true}, {0o777, me + 1, true, false}, {0o775, me + 1, true, true},
	} {
		p := filepath.Join(dir, "x")
		if os.RemoveAll(p); c.dir {
			os.Mkdir(p, 0o755)
		} else {
			os.WriteFile(p, nil, 0o644)
		}
		os.Chmod(p, c.mode)
		info, err := os.Lstat(p)
		if err != nil || foreign(info, c.uid) != c.want {
			t.Errorf("%o uid %d: %v", c.mode, c.uid, err)
		}
	}
}

// Ein Pseudoterminal steht für den Kleincontroller: Es prüft Rohmodus, Warten auf Zeichen und beide Richtungen.
func TestSerialBothWays(t *testing.T) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer m.Close()
	var n, unlock int32
	if _, _, no := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); no != 0 {
		t.Fatal(no)
	}
	if _, _, no := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); no != 0 {
		t.Fatal(no)
	}
	f := fanDev{port: fmt.Sprintf("/dev/pts/%d", n), state: filepath.Join(t.TempDir(), "stufe")}
	pressed, ended := make(chan bool, 4), make(chan error, 1)
	go func() { ended <- f.listen(func() { pressed <- true }) }()
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-ended:
		t.Fatalf("Mithören endet ohne Tastendruck: %v", err)
	case <-pressed:
		t.Fatal("Ausgeschaltet ohne Tastendruck")
	default:
	}
	if err := f.set(3); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 6)
	if _, err := io.ReadFull(m, buf); err != nil || string(buf) != "W40V40" {
		t.Errorf("gesendet %q (%v)", buf, err)
	}
	m.WriteString("`0") // Kopierknopf, dann Einschaltknopf, ohne Zeilenende
	select {
	case <-pressed:
	case <-time.After(3 * time.Second):
		t.Error("Einschaltknopf nicht erkannt")
	}
}
