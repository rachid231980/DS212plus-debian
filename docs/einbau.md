# Einbau Schritt für Schritt

**Erst die [Warnung](../README.md#zuerst-lesen) lesen.** Jeder Schritt baut auf dem vorigen auf. Klappt einer nicht, dort aufhören.

Gebraucht werden: ein Windows-PC mit WSL (für die Startstufe eine Ubuntu-, für das Abbild eine Debian-12-Umgebung), Go, ein serieller USB-Adapter mit **3,3 V**, ein Netzwerkkabel, eine Speicherkarte oder ein Stick ab 8 GB und ein zweites Laufwerk für die Sicherung. Die Beispiele nehmen `192.168.1.50` für das NAS, `192.168.1.10` für den PC und `192.168.1.1` für den Router.

## 1. Sichern, solange DSM noch läuft

1. Alle Dateien auf ein externes Laufwerk kopieren und Stichproben öffnen. Versteckte Dateien nicht vergessen.
2. Den Flash-Speicher auslesen. SSH in DSM einschalten, anmelden, dann:

   ```sh
   sudo sh -c 'cd /volume1/FREIGABE && dd if=/dev/mtd6 of=spi_flash.bin bs=64k && cat /proc/mtd && md5sum /dev/mtd6 spi_flash.bin'
   ```

   Die Datei muss 4.194.304 Bytes haben und beide Prüfsummen müssen gleich sein. `/proc/mtd` muss zu [dieser Aufteilung](hardware.md#flash-4-mb) passen, sonst aufhören.
   **Die Datei enthält Seriennummer und Netzwerkadresse. Nicht weitergeben, zweimal aufheben.**
3. Netzwerkadresse (MAC) vom Aufkleber abschreiben.
4. NAS ausschalten, beide Platten herausnehmen, beschriften und weglegen. Sie sind der Rückweg.

## 2. Seriellen Adapter anschließen

Belegung und Foto: [hardware.md](hardware.md#serieller-anschluss-jp3). Vorher nachmessen, dass TXD am Adapter 3,3 V hat und nicht 5 V. Pin 1 bleibt frei.

```powershell
powershell -ExecutionPolicy Bypass -File seriell\mithoeren.ps1 -Port COM3
powershell -ExecutionPolicy Bypass -File seriell\uboot-auslesen.ps1 -Port COM3
```

Das erste hört nur zu, das zweite hält den Bootloader an und liest seine Einstellungen. Beide schreiben nichts in den Flash.
**Im originalen Bootloader nie `bubt`, `erase`, `sflash`, `cp`, `mw` oder `protect` benutzen.** Sie können den Flash verändern.

## 3. Debian nur im Arbeitsspeicher testen

1. Von [Debians Kirkwood-Seite](https://deb.debian.org/debian/dists/bookworm/main/installer-armel/current/images/kirkwood/) in den Ordner `debian-start/original` laden: `vmlinuz-…-marvell` und `initrd.gz` (aus `netboot`) und `kirkwood-ds212.dtb` (aus `device-tree`). Prüfsummen vergleichen.
2. Startdatei bauen und bereitstellen. Windows fragt nach der Firewall: nur UDP 69 und nur für das NAS erlauben, danach wieder entfernen.

   ```powershell
   go build -C nas-start -o nas-start.exe .
   .\nas-start\nas-start.exe bauen
   .\nas-start\nas-start.exe senden -adresse 192.168.1.10 -nas 192.168.1.50
   ```
3. In einem zweiten Fenster starten, dann das NAS einschalten:

   ```powershell
   powershell -ExecutionPolicy Bypass -File seriell\debian-testboot.ps1 -Nas 192.168.1.50 -Pc 192.168.1.10 -Router 192.168.1.1
   ```

Ausschalten stellt alles wieder her. Klappt das Netzwerk hier nicht, geht es auch später nicht.

## 4. Abbild bauen und von der Karte starten

1. `nas-web-arm` bauen ([Befehl](../nas-web/README.md#für-die-ds212-bauen)).
2. Abbild bauen und auf die Karte schreiben: [stick/README.md](../stick/README.md).
3. Kernel und Startsystem aus `aus/start` für den Netzwerkstart vorbereiten, Karte vorne einstecken, starten:

   ```powershell
   .\nas-start\nas-start.exe bauen -von ORDNER-MIT-aus-start -nach debian-start\stick-senden -optionen "root=LABEL=nas-stick rootwait"
   .\nas-start\nas-start.exe senden -ordner debian-start\stick-senden -adresse 192.168.1.10 -nas 192.168.1.50
   powershell -ExecutionPolicy Bypass -File seriell\debian-testboot.ps1 -Stick -Nas 192.168.1.50 -Pc 192.168.1.10 -Router 192.168.1.1
   ```

   Mit `-Stick` liest das Skript nach dem Start Messwerte aus. Das geht nur mit einem Abbild, das mit `SERIELL_OFFEN=1` gebaut ist. Ohne wartet es vergeblich auf die Eingabezeile, das NAS läuft trotzdem.
4. Mit dem SSH-Schlüssel anmelden und das Passwort der Oberfläche setzen:

   ```sh
   ssh root@192.168.1.50
   nas-web -passwort && systemctl restart nas-web
   ```

   Dann im Browser `https://192.168.1.50` öffnen. **Unter „System“ den Lüftertest machen und hinhören**, bevor eine Platte länger läuft.

## 5. Zweite Startstufe im Arbeitsspeicher testen

`stufe2.uImage` bauen ([uboot/README.md](../uboot/README.md)). Zusammen mit `debian-start/stick-senden/ds212p.dtb` in den Ordner `debian-start/stufe2-senden` legen, diesen Ordner senden und mit `-Stufe2` starten, danach noch einmal mit `-Stufe2 -Auto`. Beim zweiten Mal muss Debian ohne Eingriff von der Karte starten.

Erst wenn das zuverlässig klappt, weiter.

## 6. Startstufe einbauen

**Ab hier wird der Flash beschrieben, und DSM startet danach nicht mehr.** Ablauf, Prüfsummen und Rückweg: [uboot/README.md](../uboot/README.md#einbauen).

## 7. Auf die Festplatten umziehen

**Ab hier werden Platten gelöscht.** Ablauf: [platten/README.md](../platten/README.md). Danach kommt die Karte heraus. Aufheben, sie ist das Rettungssystem.

## Wenn etwas nicht startet

- **Startstufe hängt:** seriell verbinden, Leertaste bei „Hit any key to stop autoboot“, dann wie in Schritt 4 über das Netzwerk starten.
- **Platte startet nicht:** Karte einstecken. Die Startstufe sucht immer zuerst auf USB.
- **Zurück zu DSM:** Synologys Kernel aus der eigenen Flash-Sicherung zurückschreiben ([Befehl](../uboot/README.md#zurück-zu-dsm)) und die alten Platten einsetzen. Dieser Weg ist vorbereitet, aber nicht erprobt.
