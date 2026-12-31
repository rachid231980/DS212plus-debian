# nas-start

Baut die Startdatei für den Test-Start der DS212+ und schickt sie über TFTP ans NAS.
Das Programm nimmt keine Dateien an, bedient nur die eine IP-Adresse, die du angibst, und hört nach 30 Minuten von selbst auf.

```powershell
go build -C nas-start -o nas-start.exe .
.\nas-start\nas-start.exe bauen
.\nas-start\nas-start.exe senden -adresse 192.168.1.10 -nas 192.168.1.50
```

`bauen` nimmt aus `debian-start/original` den Kernel (`vmlinuz-*`), das Startsystem (`initrd.*`) und `kirkwood-ds212.dtb`, alles von Debian. Es berichtigt die Gerätebeschreibung für die DS212+, hängt sie an den Kernel, setzt den Vorspann für das alte U-Boot davor und zeigt die passenden Befehle. Ergebnis in `debian-start/senden`: `uImage`, `initrd` und `ds212p.dtb`.

Damit das NAS den PC erreicht, muss die Windows-Firewall eingehend UDP-Port 69 zulassen, am besten nur für die Adresse des NAS. Danach wieder entfernen.
Tests: `go test ./...`
