// nas-start baut die Startdatei für den Test-Boot der DS212+ und schickt sie
// über TFTP ans NAS. Das Programm liest nur, es nimmt keine Dateien an.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	kernelAddr = 0x02000000 // hierhin lädt U-Boot die Startdatei
	initrdAddr = 0x04000000 // hierhin lädt U-Boot das Startsystem
	kernelLoad = 0x00008000 // von hier startet der Kernel
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "bauen":
		err = cmdBuild(os.Args[2:])
	case "senden":
		err = cmdServe(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "FEHLER:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "Aufruf: nas-start bauen  [-von debian-start/original] [-nach debian-start/senden] [-optionen ...]")
	fmt.Fprintln(os.Stderr, "        nas-start senden [-ordner debian-start/senden] -adresse IP-DES-PC -nas IP-DES-NAS")
	os.Exit(2)
}

func cmdBuild(args []string) error {
	fs := flag.NewFlagSet("bauen", flag.ExitOnError)
	from := fs.String("von", "debian-start/original", "Ordner mit den Debian-Dateien")
	to := fs.String("nach", "debian-start/senden", "Zielordner")
	options := fs.String("optionen", "rdinit=/bin/sh", "zusätzliche Angaben für den Kernel, etwa: root=LABEL=nas-stick rootwait")
	phy := fs.Uint("phy", 1, "Adresse des Netzwerkbausteins, beim DS212 ist es 1")
	fs.Parse(args)

	kernel, err := one(*from, "vmlinuz-*")
	if err != nil {
		return err
	}
	dtb, err := os.ReadFile(filepath.Join(*from, "kirkwood-ds212.dtb"))
	if err != nil {
		return err
	}
	if dtb, err = fixDTB(dtb, uint32(*phy)); err != nil {
		return err
	}
	initrd, err := one(*from, "initrd.*")
	if err != nil {
		return err
	}
	image, err := buildImage(kernel, dtb, "Debian 12 DS212+ Test", time.Now())
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(initrd, []byte{0x1f, 0x8b}) && !bytes.HasPrefix(initrd, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		return fmt.Errorf("das Startsystem ist weder mit gzip noch mit zstd gepackt")
	}
	if len(initrd)/blockSize+1 > 65535 {
		return fmt.Errorf("das Startsystem ist mit %d Bytes zu groß für TFTP", len(initrd))
	}
	if err := os.MkdirAll(*to, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*to, "uImage"), image, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*to, "initrd"), initrd, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*to, "ds212p.dtb"), dtb, 0o644); err != nil {
		return err
	}
	fmt.Printf("GEBAUT: uImage %d Bytes, initrd %d Bytes\n", len(image), len(initrd))
	fmt.Println("Befehle für U-Boot, gelten nur bis zum Ausschalten:")
	fmt.Printf("  tftpboot 0x%08x uImage\n", kernelAddr)
	fmt.Printf("  tftpboot 0x%08x initrd\n", initrdAddr)
	fmt.Printf("  setenv bootargs console=ttyS0,115200 initrd=0x%08x,%d pci=nomsi %s\n", initrdAddr, len(initrd), *options)
	fmt.Printf("  bootm 0x%08x\n", kernelAddr)
	return nil
}

func one(dir, pattern string) ([]byte, error) {
	m, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return nil, err
	}
	if len(m) != 1 {
		return nil, fmt.Errorf("genau eine Datei %s in %s erwartet, gefunden: %d", pattern, dir, len(m))
	}
	return os.ReadFile(m[0])
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("senden", flag.ExitOnError)
	dir := fs.String("ordner", "debian-start/senden", "Ordner mit den Dateien")
	addr := fs.String("adresse", "", "eigene IP-Adresse, auf der gewartet wird")
	nas := fs.String("nas", "", "einzige IP-Adresse, die Dateien bekommt")
	port := fs.Int("port", 69, "UDP-Port")
	limit := fs.Duration("dauer", 30*time.Minute, "danach beendet sich das Programm")
	fs.Parse(args)

	own, client := net.ParseIP(*addr), net.ParseIP(*nas)
	if own == nil || own.IsUnspecified() || client == nil {
		return fmt.Errorf("-adresse und -nas müssen gültige IP-Adressen sein")
	}
	srv, err := newServer(*dir, client, func(s string) { fmt.Println(time.Now().Format("15:04:05"), s) })
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: own, Port: *port})
	if err != nil {
		return err
	}
	time.AfterFunc(*limit, func() { conn.Close() })
	fmt.Printf("BEREIT: %s, nur für %s, %d Dateien, höchstens %s\n", conn.LocalAddr(), client, len(srv.files), *limit)
	srv.serve(conn)
	fmt.Println("BEENDET")
	return nil
}
