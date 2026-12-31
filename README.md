# Debian mit eigener Weboberfläche auf der Synology DS212+

Eine DS212+ von 2012 bekommt ein frisches Debian 12 und eine eigene, deutsche Weboberfläche. DSM ist danach weg, der originale Bootloader bleibt, wie er ist.

![Kontrollzentrum in der Demo, mit erfundenen Werten](docs/oberflaeche.jpg)

> **In English:** Debian 12 (armel) plus a small self-written web UI (Go, no dependencies) for the 2012 Synology DS212+ (Marvell 88F6282, 512 MB RAM). A second-stage U-Boot replaces Synology's kernel in flash, the original bootloader stays untouched. Hardware notes that may help with similar models (fan controller, buttons, LEDs, serial pinout, boot addresses) are in [docs/hardware.md](docs/hardware.md). User interface and docs are in German. **It worked on one device. You can brick yours. No warranty.**

## Zuerst lesen

- **Es lief bisher an genau einem Gerät** (Hardware-Version `DS212pv20`). Andere Modelle haben andere Adressen und Anschlüsse. Nichts davon ungeprüft übernehmen.
- **Du kannst dein NAS unbrauchbar machen.** Schritt 6 öffnet den Schreibschutz des Flash-Speichers. Geht dabei etwas am Bootloader kaputt, startet das Gerät nicht mehr. Die Rettung mit `kwboot` ist an der DS212+ nicht erprobt.
- **Die Plattenskripte löschen die gewählte Platte.** Vorher alles sichern und die Sicherung öffnen, nicht nur anschauen.
- **Nie ins offene Internet.** Debian 12 bekommt für diesen Prozessor (armel) keine Sicherheitsupdates mehr. Keine Portfreigabe im Router. Von unterwegs nur über ein VPN, das auf einem anderen, gepflegten Gerät läuft.
- Ohne seriellen Adapter (3,3 V, etwa 5 €) nicht anfangen. Er ist der einzige Weg zurück, wenn etwas nicht startet.

Alles hier ist ohne Gewähr. Du haftest selbst für dein Gerät und deine Daten.

## Was die Oberfläche kann

- Dateien: hochladen, herunterladen (Ordner als ZIP), verschieben, suchen, Papierkorb mit „Rückgängig“
- Freigaben und Benutzer für Windows und Apple (Samba): je Person und Ordner kein Zugriff, Ansehen oder Ändern
- USB: Stick oder Platte einstecken, auswählen, kopieren. Oder eine Platte dauerhaft als Ordner nutzen
- Sicherung auf eine USB-Platte mit alten Ständen, jede Datei wird zurückgelesen und verglichen
- Kontrollzentrum: Temperatur, Lüfter, Netzwerk, Spiegel, Zustand der Platten
- Fernseher (DLNA), Home Assistant, Meldungen aufs Handy über Home Assistant

Im Leerlauf belegt das ganze System rund 45 von 512 MB RAM.

**Ausprobieren ohne NAS:** Go installieren, dann unter Windows `nas-web\demo.ps1` starten. Einzelheiten in [nas-web/README.md](nas-web/README.md).

## Was erprobt ist und was nicht

| An der DS212+ gelaufen | Noch nicht |
|---|---|
| Start von Speicherkarte und Festplatte, ohne Eingriff, rund 35 s | zweite Platte im Spiegel (nur an nachgestellten Platten) |
| Lüfterregelung, Einschaltknopf, Lämpchen, Ausschalten | Ruhezustand der Platten, Wake-on-LAN |
| Freigaben mit Windows | iPhone, iPad, Fernseher |
| USB-Platten mit exFAT und ext4, 85.000 Dateien Byte für Byte verglichen | Abfrage durch ein echtes Home Assistant |
| Einspielen neuer Versionen über das Netzwerk | Rettung mit `kwboot` |

## Ordner

| Ordner | Inhalt |
|---|---|
| [`nas-web`](nas-web/README.md) | Weboberfläche und Lüfterregelung (Go) |
| [`nas-start`](nas-start/README.md) | baut die Startdatei für den Test und schickt sie über TFTP |
| [`stick`](stick/README.md) | baut das Debian-Abbild für Speicherkarte oder USB-Stick |
| [`uboot`](uboot/README.md) | zweite Startstufe und das Programm, das sie einbaut (GPL-2.0) |
| [`platten`](platten/README.md) | zieht das System auf die Festplatten um, richtet den Spiegel ein |
| `seriell` | PowerShell-Skripte zum Mithören, Auslesen und für den Test-Start |
| [`docs`](docs/einbau.md) | Einbau Schritt für Schritt, Hardware |

Der Einbau in Kurzform: sichern, Flash auslesen, seriellen Adapter anschließen, Debian nur im Arbeitsspeicher testen, von der Karte starten, Startstufe einbauen, auf die Platten umziehen. Bis zum Einbau der Startstufe lässt sich alles rückgängig machen, solange die alten Platten unangetastet im Schrank liegen. **[Zur Anleitung](docs/einbau.md)**

## Sicherheit

Was geschützt ist und welche Grenzen bleiben, steht in [nas-web/README.md](nas-web/README.md#sicherheit). Eine Lücke bitte nicht als öffentliches Issue melden, sondern über „Security“ → „Report a vulnerability“.

## Lizenz

- Alles außer `uboot/`: [MIT](LICENSE)
- `uboot/`: [GPL-2.0](uboot/LICENSE), weil es Änderungen an U-Boot enthält

Firmware, Kernel und Programme von Synology sind nicht enthalten. Synology und DiskStation sind Marken der Synology Inc., dieses Projekt hat mit der Firma nichts zu tun.

## Dank

- [lepirlouit/debian-synology-ds212j](https://github.com/lepirlouit/debian-synology-ds212j): neues U-Boot auf der DS212j. Unser Board-Code baut darauf auf.
- [tangrs: Running Debian on a Synology DS212J](https://blog.tangrs.id.au/2021/11/19/running-debian-on-a-synology-ds212j/): Test-Start über TFTP

Code und Texte sind mit Hilfe von Claude (Anthropic) entstanden.
