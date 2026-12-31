package main

import (
	"io/fs"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const largeFile = syscall.O_LARGEFILE

func diskUsage(path string) usage {
	var s syscall.Statfs_t
	if syscall.Statfs(path, &s) != nil {
		return usage{}
	}
	bs := uint64(s.Bsize)
	return usage{Total: uint64(s.Blocks) * bs, Used: uint64(s.Blocks-s.Bfree) * bs}
}

// foreign: Der Benutzer uid (Samba) kann hier nicht schreiben oder alle anderen (minidlna) nicht lesen.
func foreign(info fs.FileInfo, uid int) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	read, write := fs.FileMode(4), fs.FileMode(6)
	if info.IsDir() {
		read, write = 5, 7
	}
	perm := info.Mode().Perm()
	mine := perm&write == write || int(s.Uid) == uid && perm>>6&write == write
	return ok && !(mine && perm&read == read)
}

// changed ist die Zeit der letzten Änderung am Eintrag selbst, also auch des Verschiebens.
func changed(info fs.FileInfo) time.Time {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctim.Unix())
	}
	return info.ModTime()
}

// openSerial öffnet die Schnittstelle zum Kleincontroller mit 9600 Baud, 8N1. Dateien (im Test) bleiben, wie sie sind.
func openSerial(port string) (*os.File, error) {
	f, err := os.OpenFile(port, os.O_RDWR|os.O_APPEND|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return f, err
	}
	t := syscall.Termios{Cflag: syscall.B9600 | syscall.CS8 | syscall.CREAD | syscall.CLOCAL, Ispeed: syscall.B9600, Ospeed: syscall.B9600}
	t.Cc[syscall.VMIN] = 1 // Lesen wartet auf ein Zeichen, statt sofort „Ende“ zu melden
	var no syscall.Errno
	c, err := f.SyscallConn()
	if err == nil {
		err = c.Control(func(fd uintptr) {
			_, _, no = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCSETS, uintptr(unsafe.Pointer(&t)))
		})
	}
	if err == nil && no != 0 {
		err = no
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// fadviseDrop ruft posix_fadvise(DONTNEED) auf, das die Standardbibliothek nicht anbietet.
func fadviseDrop(f *os.File, arch string) {
	const dontNeed = 4
	switch arch {
	case "arm": // hier steht der Rat vor Anfang und Länge, beide 64 Bit breit
		syscall.Syscall6(270, f.Fd(), dontNeed, 0, 0, 0, 0)
	case "amd64":
		syscall.Syscall6(221, f.Fd(), 0, 0, dontNeed, 0, 0)
	}
}
