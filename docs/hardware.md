# Hardware der DS212+

An einem Gerät (`DS212pv20`, Board-ID 27) gemessen oder in Synologys Startskripten und dem GPL-Kernel (`linux-2.6.32`, Ordner `6281`) nachgelesen. Wo etwas nur gelesen und nicht geprüft ist, steht es dabei.

| | |
|---|---|
| Prozessor | Marvell 88F6282 A1, 2,0 GHz, ARMv5TE (`armel`, 32 Bit) |
| Arbeitsspeicher | 512 MB DDR3, zwei Bereiche zu 256 MB |
| Flash | 4 MB SPI, M25P32 |
| Netzwerk | 1 Gbit/s, Baustein an Adresse **1** (Linux nimmt 8 an) |
| Uhr | Ricoh RS5C372 an I²C `0x32` (Linux nimmt einen S35390A an `0x30` an) |
| Platten | SATA im Prozessor, Strom über GPIO 30 (Platte 1) und 34 (Platte 2) |
| Kartenleser vorne | hängt intern an USB, erscheint als `/dev/sdX` |
| Originaler Bootloader | U-Boot 1.1.4 (2.12.2011), Marvell 3.5.9 |

Die drei Abweichungen von Linux' `kirkwood-ds212.dts` (Netzwerk, Uhr, Lüfter) berichtigt [`nas-start/fdt.go`](../nas-start/fdt.go) in der fertigen Datei. Ohne die erste ist das NAS nicht erreichbar.

## Serieller Anschluss (JP3)

115200 Baud, 8N1, **3,3 V**, Raster 2,0 mm. Ein weißer 3-poliger Stecker mit 2,0 mm Raster passt auf die hintere Reihe. Übliche Jumper-Kabel haben 2,54 mm und passen nicht.

<img src="stecker-jp3.jpg" alt="Stecker JP3: hinten 2 Masse, 4 TX, 6 RX, vorne 1 ist 3,3 Volt und bleibt frei" width="420">

| Pin | Am NAS | An den Adapter |
|---|---|---|
| 1 | 3,3 V | frei lassen |
| 2 | Masse | GND |
| 4 | TX, NAS sendet | RXD |
| 6 | RX, NAS empfängt | TXD |

**Gehäuse öffnen:** Frontblende abziehen, beide Einschübe herausziehen. Die linke Hälfte hält mit zwei Kunststoffnasen an der senkrechten Metallstrebe vorne: über die Strebe drücken, Hälfte ein Stück nach hinten schieben, NAS auf die rechte Seite legen, abheben. `JP3` liegt hinten neben dem Lüfterstecker (`JP2`).

## Flash (4 MB)

| Bereich | Name | Ab | Größe | Inhalt |
|---|---|---|---|---|
| `mtd0` | RedBoot | `0x000000` | 512 KB | Bootloader, **nie beschreiben** |
| `mtd1` | zImage | `0x080000` | 2 MB | Synologys Kernel, hier kommt die zweite Startstufe hin |
| `mtd2` | rd.gz | `0x280000` | 1,25 MB | Startsystem |
| `mtd3` | vendor | `0x3C0000` | 64 KB | Netzwerkadresse und Seriennummer |
| `mtd4` | RedBoot config | `0x3D0000` | 128 KB | |
| `mtd5` | FIS directory | `0x3F0000` | 64 KB | |

DSM zeigt zusätzlich `mtd6`, den ganzen Speicher.

**Schreibschutz:** Statusregister `0x9c` heißt, der ganze Chip ist gesperrt. Schreiben und Löschen bleiben dann **ohne Fehlermeldung** wirkungslos. Der Schutz gilt immer von oben nach unten. Um `mtd1` zu öffnen (`0x98`), muss die untere Hälfte auf, dazu gehört auch der Bootloader.

## Originaler Bootloader

- Anhalten: eine Taste bei „Hit any key to stop autoboot“, dann erscheint `Marvell>>`.
- Er liest weder USB noch SATA. Laden geht nur über das Netzwerk (`tftpboot`).
- Er führt beim Einschalten `bootm F8080000 F8280000` aus. Alles, was in `mtd1` als `uImage` liegt, startet also.
- Er liegt selbst ab `0x00600000` im RAM. Dateien erst ab `0x00800000` laden.
- Er lässt auf ARMv5 die Prüfung für ungerade Adressen eingeschaltet. Daran stürzt ein neues U-Boot im SPI-Treiber ab, siehe `uboot/0003-…patch`.
- Seine Netzwerkadresse (`00:50:43…`) ist nur ein Platzhalter. Die echte steht in `mtd3`.
- Kernel-Angaben: `pci=nomsi` vermeidet eine Warnung von USB 3. Das Startsystem über `initrd=Adresse,Größe` übergeben, nicht als zweite Adresse bei `bootm`.

## Kleincontroller an `/dev/ttyS1`

9600 Baud, 8N1. Er steuert Lüfter, Lämpchen, Piepser und Strom. Ein Zeichen ist ein Befehl:

| Zeichen | Wirkung |
|---|---|
| `W40`, `V23` bis `V99` | Lüfter: Takt 40 Hz, Leistung in Prozent |
| `4` `5` `6` | Einschaltknopf an, blinkt, aus |
| `7` `8` `9` | Status aus, grün, blinkt grün |
| `:` `;` | Status orange, blinkt orange |
| `@` `A` `B` | USB-Lämpchen an, blinkt, aus |
| `2` `3` | kurzer, langer Ton |
| `1` `C` | **Strom sofort aus, Neustart: nie direkt senden** |

Er sendet `0`, wenn der Einschaltknopf rund 3 Sekunden gedrückt ist, und `` ` `` für den Kopierknopf.

**Lüfter:** Linux' `gpio_fan` meldet Erfolg, ändert aber nichts. GPIO 35 ist der Drehzahlmesser und kein Alarm. Lässt man den Treiber an, kostet er rund 16 % Rechenleistung.

| Leistung | Wechsel am Drehzahlmesser in 4 s |
|---|---|
| 23 % (nach dem Einschalten) | 266 |
| 40 % | 437 |
| 60 % | 664 |
| 99 % | 1190 |

DSM regelt laut `scemd.xml` in der Einstellung „Kühl“ ab 37, 41, 47, 53 und 55 °C hoch und schaltet bei 61 °C aus.

**Ausschalten** erledigt der Kernel-Treiber `qnap_power_off`.

## Plattenlämpchen

Pin 21 und 23 gehören zum ersten Einschub, 20 und 22 zum zweiten. Der SATA-Baustein steuert sie selbst. Orange heißt dort nur „Platte steckt“ und ist kein Fehler. Unter Debian ist Platte 1 `ata5` und Platte 2 `ata6`.

## Quellen

- [`kirkwood-ds212.dts`](https://github.com/torvalds/linux/blob/master/arch/arm/boot/dts/marvell/kirkwood-ds212.dts) und [`kirkwood-synology.dtsi`](https://github.com/torvalds/linux/blob/master/arch/arm/boot/dts/marvell/kirkwood-synology.dtsi) im Linux-Kernel
- [Pinbelegung an einer DS212+, 2012](https://wrgms.com/recovering-a-failed-synology-diskstation-ds2xx-serial/) und [SynoForum](https://www.synoforum.com/threads/how-to-connect-the-uart-for-different-nas-devices.16210/)
- [Kernel-Treiber „synology microp“ (Entwurf)](https://lkml.iu.edu/hypermail/linux/kernel/2603.3/11154.html)
- [`kwboot`](https://manpages.debian.org/bookworm/u-boot-tools/kwboot.1.en.html)
