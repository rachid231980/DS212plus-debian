# nas-web

Weboberfläche für das Debian-NAS: Dateien, Kontrollzentrum, Freigaben und Benutzer, System.
Nur für das Heimnetz. **Keine Portfreigabe im Router.**

## Demo auf dem PC (PowerShell, im Ordner `nas-web`)

Braucht [Go](https://go.dev/dl/), geprüft mit 1.27.5. Nur auf diesem PC erreichbar, ändert nichts am System.

```powershell
powershell -ExecutionPolicy Bypass -File .\demo.ps1
```

Dann http://localhost:8137 öffnen, Demo-Passwort: `demo-nur-lokal`. Tests: `go test ./...`

## Für die DS212+ bauen

```powershell
$env:GOOS="linux"; $env:GOARCH="arm"; $env:GOARM="5"; go build -trimpath -ldflags="-s -w" -o nas-web-arm .
```

## Datenplatten als Spiegel (RAID 1)

System, Startbereich und Daten liegen zusammen auf den beiden Platten, jeder Teil gespiegelt. Eingerichtet wird das mit den Skripten in [`platten`](../platten/README.md), dort steht auch der Ablauf. **Sie löschen die gewählte Platte.** Der Umzug auf die erste Platte lief an der DS212+, die zweite Platte ist bisher nur an nachgestellten Platten geübt.

Größte mögliche Platte: 16 TB (32-Bit-Prozessor). Empfohlen sind höchstens 4 TB, weil die Dateisystem-Prüfung mit 512 MB RAM bei größeren Platten sehr lange dauern oder scheitern kann.

`/srv/nas` ist mit `nofail` eingetragen: Ohne diese Angabe bleibt das NAS bei einer defekten Platte beim Start stehen, ohne Netzwerk. Fehlt `/srv/nas`, starten `nas-web` und `minidlna` absichtlich nicht, damit nichts auf der Systempartition landet. Home Assistant meldet dann „NAS nicht erreichbar“, SSH geht weiter.

`nas-web` liest `/proc/mdstat` und meldet einen unvollständigen Spiegel auf jeder Seite und über Home Assistant. Ein Spiegel ersetzt keine Sicherung.

## Auf dem NAS einrichten (als root)

```sh
# ohne Empfehlungen: rund 120 Pakete weniger, darunter Grafiktreiber
apt install --no-install-recommends ntfs-3g minidlna samba samba-vfs-modules logrotate smartmontools hdparm ethtool wsdd2 avahi-daemon
systemctl disable --now minidlna               # nas-web schaltet ihn bei Bedarf ein
systemctl disable --now nmbd smartmontools     # nicht nötig und schreiben immer wieder auf die Platte
mkdir -p /etc/systemd/system/minidlna.service.d /etc/systemd/journald.conf.d
printf "[Unit]\nRequiresMountsFor=/srv/nas\n" > /etc/systemd/system/minidlna.service.d/nas.conf   # sonst startet er vor der Datenplatte
printf "[Journal]\nStorage=volatile\n" > /etc/systemd/journald.conf.d/nas.conf   # Protokoll im RAM, sonst schlafen die Platten nie
useradd --system --no-create-home --shell /usr/sbin/nologin nasdaten
install -d -o nasdaten -g nasdaten /srv/nas
install -m 755 nas-web-arm /usr/local/bin/nas-web
install -m 644 nas-web.service nas-luefter.service /etc/systemd/system/
touch /etc/samba/nas-web-shares.conf
cp -n /etc/samba/smb.conf /etc/samba/smb.conf.original
cat > /etc/samba/smb.conf <<EOF   # ersetzt die Vorgabe, die auch Drucker und Heimordner freigibt
[global]
   server role = standalone server
   workgroup = WORKGROUP
   map to guest = never
   load printers = no
   disable spoolss = yes
   disable netbios = yes
   include = /etc/samba/nas-web-shares.conf
EOF
testparm -s
nas-web -passwort
systemctl restart smbd wsdd2
systemctl enable --now nas-luefter nas-web
```

Danach im Browser `nas` oder die IP-Adresse eingeben, Port 80 leitet auf HTTPS (443) weiter. Der Browser warnt einmal wegen des selbst erstellten Zertifikats.

## Dateien und Papierkorb

Ganz oben stehen Kacheln, in den Ordnern eine Liste wie im Explorer: Name, Geändert, Typ, Größe.
- Antippen einer Spalte sortiert, nochmal antippen dreht um. Die Wahl gilt für alle Ordner und bleibt im Browser gespeichert. Ordner stehen immer oben, „Folge 2“ kommt vor „Folge 10“.
- Die Liste lädt beim Scrollen je 200 Einträge nach. Nach dem Löschen bleibt sie an derselben Stelle.
- „Auswählen“ zeigt Kästchen: antippen, dann unten „Verschieben“ oder „In den Papierkorb“. „Alle auswählen“ nimmt auch die Dateien, die noch nicht geladen sind. Am PC gehen auch Strg-Klick, Umschalt-Klick für einen Bereich, Strg+A und Escape. In Suchergebnissen geht es genauso.
- Einzelnes verschiebst du über „…“. Im Fenster wählst du den Ordner oder legst darin einen neuen an.
- Nach dem Löschen und Verschieben gibt es „Rückgängig“. Beim Verschieben gilt es für das letzte Mal und bis zum Neustart des Programms, zwischen zwei Platten gibt es keins.
- Zwischen RAID und externer USB-Platte wird kopiert. Das läuft im Hintergrund weiter, auch ohne Browser, mit Fortschritt und „Anhalten“. Ein Original verschwindet erst, wenn seine Kopie samt Namen fest auf der anderen Platte steht. Nach einem Neustart oder Stromausfall liegt der Rest am alten Ort, dann einfach noch einmal verschieben. So lange lässt sich die Platte nicht sicher entfernen.
- Verschieben überschreibt nie. Gibt es den Namen am Ziel schon, bleibt die Datei liegen und wird genannt. Nur zwischen zwei Platten kommt ein Ordner, den es am Ziel schon gibt, mit diesem zusammen.
- Zusammen Gelöschtes ist im Papierkorb ein Eintrag je Ordner. Er lässt sich ganz oder einzeln wiederherstellen.
- „Suchen“ findet Namen in diesem Ordner und allen Unterordnern, auf „Alle Dateien“ im ganzen NAS. Groß- und Kleinschreibung und Umlautpunkte sind egal. Nach 300 Treffern oder 10 Sekunden ist Schluss. Gesucht wird nur in Namen, nicht im Inhalt.
- Gelöschtes liegt in `/srv/nas/.papierkorb`, Vorgabe 30 Tage, einstellbar auf der Seite „Papierkorb“ (Nie, 7, 30, 90). So lange belegt es Platz.
- Über das Netzlaufwerk Gelöschtes legt Samba (`vfs_recycle`) unsichtbar in `<Ordner>/.papierkorb` ab. `nas-web` holt es beim Öffnen des Papierkorbs und einmal am Tag von dort ab.
- Überschriebene Dateien und Zwischendateien (`*.tmp`, `~$*`, `._*`) landen nicht im Papierkorb.
- Hochladen, Umbenennen und Wiederherstellen überschreiben nie etwas. Eine hochgeladene Datei erscheint erst, wenn sie ganz gespeichert ist.
- `lost+found`, versteckte Ordner und Systemordner von Windows und DSM (`@eaDir`, `#recycle`) zeigt die Oberfläche nicht.
- Freigegebene Ordner lassen sich erst umbenennen oder löschen, wenn niemand mehr Zugriff hat.

## Neue Version einspielen

Geht über das Netzwerk, ohne serielles Kabel. Zuerst für das NAS bauen, dann in PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File .\nas-web\einspielen.ps1 -Nas 192.168.1.50
```

Das Skript prüft die Datei, tauscht `/usr/local/bin/nas-web` aus und startet Oberfläche und Lüfterregelung neu (rund 12 Sekunden).
Startet die neue Version nicht, kommt die alte von selbst zurück. Die vorige Version bleibt als `nas-web.alt` liegen.
Dateien, Benutzer und Freigaben bleiben unberührt.

**Fernzugang:** eigener SSH-Schlüssel `~\.ssh\id_ed25519_nas`, Zugriff als root. Nie weitergeben oder in die Cloud legen.
Beim ersten Mal von Hand anmelden und den Fingerabdruck bestätigen, sonst lehnt `einspielen.ps1` ab. Auf dem NAS zeigt ihn `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`.
Sperren: auf dem NAS die Zeile des Schlüssels aus `/root/.ssh/authorized_keys` löschen. Anmelden:

```powershell
ssh -i $HOME\.ssh\id_ed25519_nas -o UserKnownHostsFile=$HOME\.ssh\known_hosts_nas root@192.168.1.50
```

## Symbole und Farben

Ordner wie Fotos, Musik oder Videos bekommen ihr Symbol nach dem Namen. Selbst Gewähltes steht in `/etc/nas-web/ordner.json`.

## Herunterladen

Das Symbol in jeder Zeile lädt eine Datei oder einen ganzen Ordner, am Handy über „…“. Mit „Auswählen“ geht es für mehrere zusammen.
- Ordner und mehrere Dateien kommen als eine ZIP-Datei. Sie entsteht beim Senden und belegt auf dem NAS keinen Platz. Verkleinert wird nicht, das bringt bei Fotos nichts und wäre für das alte NAS zu langsam.
- Versteckte Dateien und Systemordner fehlen darin, `.picasaoriginals` ist dabei.
- Lässt sich eine Datei nicht lesen, bricht der Download ab, statt sie still wegzulassen.
- Der Browser zeigt keine Restzeit, weil die Größe vorher nicht feststeht. Für sehr große Ordner ist der Weg über den Explorer besser.

## Freigaben

Pro Person und Ordner: Kein Zugriff, Ansehen oder Ändern. Wer keinen Zugriff hat, sieht den Ordner im Netzwerk nicht.
Sonderzeichen im Ordnernamen fallen nur im Netzwerk weg: `-= Urlaub =-` erscheint dort als `Urlaub`, der Ordner selbst bleibt, wie er ist. Nicht freigebbar sind Namen mit `%`, mit zwei Leerzeichen hintereinander oder ohne Buchstaben und Ziffern.
Den NAS-Namen zeigen `wsdd2` (Windows) und `avahi-daemon` (Apple) an. Beide geben keine Ordner frei.
Mit Samba 4.17 aus Debian 12 und zwei Personen geprüft: Ansehen lässt kein Schreiben zu, fremde Ordner fehlen in der Liste, entzogene Rechte trennen offene Verbindungen. Mit Windows an der DS212+ benutzt, mit iPhone und iPad noch nicht.

## USB-Kopierer

Ein Neustart des NAS oder der Oberfläche bricht eine laufende Kopie ab. Danach „Ordner auswählen“ und dieselben Ordner nochmal ankreuzen, schon Kopiertes wird übersprungen. `einspielen.ps1` lehnt deshalb ab, solange kopiert oder übertragen wird.

Beim Einstecken kopiert `nas-web` alles nach `Import/<Datum>`, die Ordner des Sticks bleiben erhalten. Der Stick wird nur zum Lesen eingehängt.
- Schon Kopiertes wird übersprungen, auch wenn du es auf dem NAS verschoben hast (Merkliste `/etc/nas-web/usb-kopiert.txt`). „Nochmal kopieren“ übergeht sie.
- **„Ordner auswählen“** kopiert nur, was du ankreuzt, auch aus Unterordnern. Der Weg bleibt erhalten, etwa `Import/<Datum>/Fotos/2019`. Nach „Anhalten“ geht es mit derselben Auswahl weiter.
- Überschrieben wird nie: gleicher Name, andere Datei ergibt „Name (2)“. Mindestens 1 GB bleibt frei, sonst startet die Kopie nicht.
- Ausgelassen: versteckte Dateien (außer `.picasaoriginals`, dort liegen die Originale bearbeiteter Fotos), Verknüpfungen, Systemordner wie `System Volume Information` und Synologys `@eaDir` und `#recycle`.
- Was beim Start des NAS schon steckt oder fest eingehängt ist (`/etc/fstab`), wird nicht von selbst kopiert, ebenso Platten ab 200 GB. **Sicherungsplatte beim ersten Einstecken auf „Nie von diesem Gerät“ setzen.**
- Lesbar: FAT32, exFAT, NTFS, HFS+, ext2/3/4.

FAT32, exFAT, NTFS und ext4 unter Debian 12 mit Abbildern geprüft (Umlaute, Uhrzeiten, Stick bleibt unverändert), das Erkennen beim Einstecken mit einem nachgebildeten USB-Stick (exFAT). An der DS212+ mit zwei echten Platten benutzt: exFAT (85.000 Dateien, 305 GB, 38 MB/s, danach Byte für Byte verglichen) und ext4. Die Kopiertaste vorne ist nicht belegt.

## Externe USB-Platte als Speicher

Beim Einstecken „Als Speicher verwenden“ wählen und einen Namen geben, etwa „Filme“. Die Platte wird direkt als `/srv/nas/Filme` eingehängt und funktioniert wie jeder andere Ordner: Dateien, Freigaben, Fernseher, Papierkorb. Ab 200 GB kopiert das NAS nie von selbst, sondern fragt.

- Formate: ext4 (auch von DSM), ext2/3, exFAT, FAT32, NTFS. Es wird nichts formatiert. HFS+ geht nur zum Kopieren.
- **Nicht gespiegelt.** Geht die Platte kaputt, ist der Inhalt weg.
- Vor dem Abziehen „Sicher entfernen“. Läuft noch ein Film oder ein Download, sagt die Seite das, und die Platte bleibt verbunden.
- Fehlt die Platte, steht der Ordner grau da. Freigabe und Fernseher blenden ihn aus, die Rechte bleiben gespeichert. Hochladen wird abgelehnt, damit nichts auf den internen Platten landet. Beim nächsten Einstecken kommt alles von selbst zurück, auch nach einem Neustart.
- Ohne „Sicher entfernen“ abgezogen: Nach 2 Minuten erscheint ein Problem, auch in Home Assistant.
- Gelöschtes bleibt auf derselben Platte, in `.nas-papierkorb`.
- ext-Platten vom alten NAS: Im Hintergrund bekommen Dateien, die Samba nicht ändern oder der Fernseher nicht lesen kann, den Besitzer `nasdaten` und Leserechte. Der Rest bleibt, wie er ist.
- „Nicht mehr verwenden“ entfernt Ordner, Freigaben und Fernseher. Die Dateien auf der Platte bleiben.
- Erkannt wird die Platte an der Kennung ihres Dateisystems (`speicher` in `einstellungen.json`), der Anschluss ist egal.
- Große Platten brauchen ein eigenes Netzteil. Wann sie einschlafen, regelt das Gehäuse, nicht `nas-web`.

Unter Debian 12 mit nachgebildeter USB-Platte (USB/IP) geprüft: ext4 mit fremden Besitzern, exFAT, FAT32 und NTFS, auch gleichzeitig, sicher entfernt, mitten im Schreiben abgezogen, Dienst neu gestartet. **Mit einer echten Platte als dauerhaftem Ordner an der DS212+ noch nicht erprobt.**

## Sicherung auf eine USB-Platte

Der Spiegel schützt nur vor einer kaputten Platte, nicht vor Löschen, Diebstahl oder Schädlingen. Dafür gibt es die Sicherung.

- Einrichten: Platte anstecken, auf ihrer Karte „…“, „Für die Sicherung verwenden“. Danach genügt Anstecken, der Rest geht von selbst. Mehrere Platten im Wechsel gehen auch.
- Geschrieben wird nur in `NAS-Sicherung` auf der Platte: `Aktuell` ist das Abbild der Ordner, `Alte Stände/<Datum>` enthält alles, was ersetzt oder gelöscht wurde. Von selbst gelöscht wird dort nie etwas.
- Jede Datei wird nach dem Schreiben von der Platte zurückgelesen und verglichen. Erst dann ersetzt sie den alten Stand.
- Umbenannte und verschobene Ordner werden auch auf der Platte nur verschoben (gleicher Dateiname, gleiche Größe, gleiches Datum).
- Papierkorb und externe Platten werden nicht gesichert. Einzelne Ordner lassen sich unter „System“, „Sicherung“ abwählen.
- Zurückholen: Karte der Platte, „…“, „Dateien zurückholen“. Die Dateien landen in `Import/<Datum>`. Oder die Platte am PC öffnen, es sind normale Dateien.
- Nach 35 Tagen ohne Sicherung erinnert das NAS, auch über Home Assistant.
- Test mit echten Dateisystemen, nur mit Übungsdatei: `NAS_DEV=/dev/loop0 NAS_FS=exfat unshare -m ./nas-test -test.run Real`

## Dateien prüfen

Einmal im Monat zwischen 1 und 5 Uhr, zuerst der Spiegel, in der nächsten freien Zeit die Dateien. Reicht eine Nacht nicht, geht es in der nächsten weiter.

- Spiegel: `check` in `/sys/block/md*/md/sync_action`. Debian hätte dafür eigene Zeitpläne, die sind hier aus (kein cron, `mdcheck_start.timer` nicht aktiv).
- Dateien: Zu jeder Datei steht eine Prüfsumme in `/etc/nas-web/pruefsummen.txt`. Ist der Inhalt anders, Größe und Datum aber gleich, gilt sie als beschädigt und wird gemeldet. Repariert wird nicht von selbst, die gute Fassung kommt aus der Sicherung.

Was sich nicht lesen ließ, steht getrennt davon als „nicht lesbar“ da und wird in der nächsten Nacht noch einmal versucht.

## Dateien über 2 GB

Go setzt bei `os.Root` das Kennzeichen `O_LARGEFILE` nicht. Auf dem 32-Bit-Prozessor des NAS war darum bis zum 31.12.2026 bei 2 GB Schluss: Prüfen, Hoch- und Herunterladen, USB-Kopierer und Sicherung scheiterten, 14 heile Videos galten als beschädigt. Alle Dateizugriffe laufen jetzt über `bigRoot` in `big.go`. Nie `os.OpenRoot` direkt benutzen.

Test, nur als 32-Bit-Programm aussagekräftig: `GOOS=linux GOARCH=386 go test -c`, dann unter Linux mit `NAS_BIG=1` und `-test.run TestBig` starten (etwa 35 s, braucht 4 GB Platz). Mit `NAS_BIG=5` nehmen die Tests 5-GB-Dateien und prüfen auch die Grenze bei 4 GB (gut 1 min, 6 GB Platz).

## Sicherheit

Geprüft am 31.12.2026 mit Hilfe von Claude, nicht von einer unabhängigen Stelle: ganzer Code gelesen, Angriffe an einer Kopie ausprobiert. Die Angriffe laufen als Tests weiter (`gate_test.go`).

- **Nur Heimnetz:** Anfragen von öffentlichen Adressen werden vor der Anmeldung abgewiesen, und die Oberfläche meldet sie. Das ist ein Sicherheitsnetz und kein Freibrief für eine Portfreigabe: SSH und Samba prüfen das nicht, und hinter einem Proxy sieht jede Anfrage aus wie eine aus dem Heimnetz.
- **Überlast:** höchstens 200 Verbindungen, 50 je Gerät. Ohne Anmeldung hat jede Anfrage 30 Sekunden.
- **Anmeldung:** nach 5 falschen Passwörtern 5 Minuten Sperre, für alle Geräte. Wer angemeldet ist, bleibt es.
- **Samba:** nach 30 falschen Passwörtern ist der Benutzer 10 Minuten gesperrt, ein neues Passwort hebt das auf. Ohne Anmeldung nennt Samba keine Benutzernamen.
- **Dateien:** Jeder Zugriff bleibt in `/srv/nas` (`os.Root`), auch über Links. Programme starten ohne Shell.

Bekannte Grenzen:

- Der Dienst läuft als root, weil er Benutzer anlegt, Platten einhängt und ausschaltet. Eine Lücke darin beträfe das ganze NAS.
- Debian 12 bekommt für diesen Prozessor (armel) keine Sicherheitsupdates mehr.
- Ein präparierter USB-Stick trifft den ungepflegten Kernel. Fremde Sticks zuerst am PC prüfen.
- Das Zertifikat ist selbst erstellt. Wer die Warnung im Browser bei jedem Gerät wegklickt, bemerkt einen Lauscher im Heimnetz nicht.
- minidlna zeigt auch verkleinerte Bilder zu Links, die aus dem freigegebenen Ordner hinausführen.

## Was dieses NAS bewusst nicht hat

| Nicht dabei | Warum |
|---|---|
| ZFS, Btrfs, Schnappschüsse | 512 MB Speicher und ein alter Prozessor. Ersatz: Papierkorb, alte Stände in der Sicherung, Prüfsummen |
| Docker, virtuelle Maschinen, Home Assistant | zu groß für dieses Gerät, gehört auf einen anderen Rechner |
| Zugriff aus dem Internet, Anmeldung in zwei Schritten | von außen nicht erreichbar, unterwegs nur über ein VPN auf einem anderen Gerät |
| Verschlüsselte Platten | bremst stark, und nach jedem Neustart müsste jemand das Passwort eingeben |
| SSD-Zwischenspeicher, 2,5-Gbit-Netz | keine Anschlüsse dafür |
| NFS, WebDAV, Gruppen, Platzgrenzen je Person | für einen Haushalt mit Windows und iPad nicht nötig |

## Fernseher (DLNA)

Beim Ordner „…“, „Am Fernseher zeigen“. `nas-web` schreibt dann `/etc/minidlna.conf` und startet `minidlna`. Ist kein Ordner gewählt, ist der Dienst aus.
**DLNA kennt kein Passwort:** Jeder im Heimnetz sieht die Bilder und Videos in diesen Ordnern. Es wird nichts umgewandelt, das Format muss der Fernseher selbst können. Über ein VPN erscheint das NAS dort meist nicht.
Keine symbolischen Links (`ln -s`) in gezeigte Ordner legen: `minidlna` zeigt sonst Vorschaubilder aus dem Zielordner.
Mit echtem minidlna 1.3.3 (Ubuntu) und Fotos am PC geprüft: Papierkorb und nicht gewählte Ordner bleiben unsichtbar, Ausschalten wirkt. **Noch offen:** Videos, der Fernseher selbst und ob die Platten noch einschlafen.

## Home Assistant und Handy-Meldungen

Unter „System“ „Verbinden“ wählen und den gezeigten Text in `configuration.yaml` einfügen. Er enthält Sensoren und zwei Automationen: neues Problem (nach 5 Minuten) und NAS nicht erreichbar (nach 15 Minuten).
`GET /api/status` liefert nur Messwerte und verlangt `Authorization: Bearer <Schlüssel>`. Gespeichert ist nur die Prüfsumme des Schlüssels.
Die Abfrage liest aus dem Arbeitsspeicher und weckt keine Platte. **Mit echtem Home Assistant noch nicht erprobt.**

## Passwörter

Das eigene unter „System“, das einer Person unter „Freigaben“. Eigenes vergessen: auf dem NAS `nas-web -passwort`, dann `systemctl restart nas-web`.

## Kontrollzentrum

Temperatur, Netzwerk und Prozessor der letzten 24 Stunden, ein Wert alle 5 Minuten. Die Zeitachse beginnt bei 60 Minuten und wächst mit. Verlauf und Ereignisse stehen im Arbeitsspeicher und kommen erst beim Beenden nach `/etc/nas-web/verlauf.json`, damit das Mitschreiben keine Platte weckt. Nach einem Stromausfall beginnen sie neu.

## Einstellungen im Programm

Unter "System", gespeichert in `/etc/nas-web/einstellungen.json` und nach jedem Start neu gesetzt:

- Ruhezustand der Platten, Vorgabe 20 Minuten wie bei DSM. `nas-web` zählt selbst die Zugriffe und legt unbenutzte Platten mit `hdparm -y` schlafen. Der Zeitgeber der Platte (`hdparm -S`) allein reicht nicht, weil ihn die Temperaturabfrage zurücksetzen kann. Liegt Debian auf denselben Platten, können andere Dienste sie trotzdem wecken.
- Wake-on-LAN (`ethtool`). Offen: Ob die DS212+ unter Debian damit wirklich aufwacht.
- Lüftertest: 8 Sekunden voll, 8 Sekunden leise, danach fragt die Seite, ob du es hörst.

"Platte 1" ist der erste Schacht (SATA-Anschluss 1, unter Debian `ata5`), "Platte 2" der zweite (`ata6`). Vor dem Ziehen einer Platte trotzdem die Seriennummer vergleichen.

## Lüfter

`nas-luefter` regelt alle 30 Sekunden nach der wärmsten internen Platte:

| Temperatur | bis 35 | bis 38 | bis 41 | bis 44 | bis 47 | darüber |
|---|---|---|---|---|---|---|
| Stufe | 1 | 2 | 3 | 4 | 5 | 6 |
| Leistung | 23 % | 31 % | 40 % | 60 % | 75 % | 99 % |

Schlafende Platten: Stufe 1. Temperatur unbekannt oder keine Platte: mindestens Stufe 3. Dienst beendet: Stufe 6.
Ab 61 °C (zweimal hintereinander) fährt das NAS herunter, wie beim originalen DSM.
**An der echten DS212+ gemessen (30.12.2026):** Der Lüfter hängt am Kleincontroller (`/dev/ttyS1`, 9600 Baud). `W40` setzt den Takt, `V23` bis `V99` die Leistung. Der Drehzahlmesser an GPIO 35 bestätigt es. Über `gpio_fan` ändert sich nichts, obwohl der Treiber Erfolg meldet.

## Knöpfe und Lämpchen

| Am Gehäuse | Bedeutung |
|---|---|
| Einschaltknopf blinkt | NAS startet oder fährt herunter |
| Einschaltknopf leuchtet | Oberfläche ist bereit |
| Status grün | alles in Ordnung |
| Status blinkt orange | Hinweis in der Oberfläche unter „System“ ansehen |
| Einschaltknopf rund 3 Sekunden drücken | kurzer Ton, NAS fährt sauber herunter |

Den Knopf überwacht `nas-luefter`, die Lämpchen stellt `nas-web`. Der Kopierknopf hat noch keine Aufgabe.
