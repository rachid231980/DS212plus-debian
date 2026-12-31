#!/bin/bash
# Zieht das laufende System von der Speicherkarte auf eine leere Festplatte um.
# Laeuft als root auf dem NAS. DIE GEWAEHLTE PLATTE WIRD GELOESCHT.
#   bash umzug.sh                       zeigt die Platten, aendert nichts
#   bash umzug.sh SERIENNUMMER          zeigt, was passieren wuerde, aendert nichts
#   bash umzug.sh SERIENNUMMER --loeschen   macht es
# Danach liegen Start, System und Daten auf je einem Spiegel, dem die zweite Platte noch fehlt.
set -euo pipefail
export LC_ALL=C
. "$(dirname "$0")/gemeinsam.sh"

SN=${1:-}; TUN=${2:-}
[ -n "$SN" ] || { liste; exit 0; }
[ -z "$TUN" ] || [ "$TUN" = --loeschen ] || stopp "unbekannte Angabe: $TUN"
P=$(finde "$SN")
# In nicht-loeschen steht die Seriennummer der Platte, die als Reserve mit allen alten Daten bleibt.
if grep -qxsF "$SN" "$(dirname "$0")/nicht-loeschen"; then stopp "Diese Platte ist als Reserve gesperrt (Datei nicht-loeschen)."; fi
beschreibe "$P"
pruefe_frei "$P"
if neuer_spiegel "$P"; then stopp "Auf dieser Platte liegt schon ein umgezogenes System."; fi
if [ -z "$TUN" ]; then
  echo "NUR ANGESEHEN: nichts geaendert. Mit --loeschen wird diese Platte geloescht."
  exit 0
fi
[ -e /dev/md/start ] || [ -e /dev/md/system ] || [ -e /dev/md/daten ] && stopp "Es gibt schon einen Spiegel mit diesem Namen."

N=/mnt/umzug
DIENSTE="nas-web smbd minidlna"
aufraeumen() {
  set +e
  for m in dev/pts dev proc sys srv/nas boot ""; do mountpoint -q "$N/$m" && umount "$N/$m"; done
  [ -z "${LIEFEN:-}" ] || systemctl start $LIEFEN
}
trap aufraeumen EXIT

echo "SCHRITT 1: Platte aufteilen"
leere "$P"
GROESSE=$(blockdev --getsize64 "$P")
# 1 GB Start, 10 GB System, Rest Daten. 200 MB bleiben frei, falls eine Ersatzplatte etwas kleiner ist.
DATEN=$(( GROESSE / 1048576 - 1 - 1024 - 10240 - 200 ))
[ $DATEN -gt 1024 ] || stopp "Die Platte ist zu klein."
sfdisk -q "$P" <<T
label: gpt
start=1MiB, size=1024MiB, type=raid, name=start
size=10240MiB, type=raid, name=system
size=${DATEN}MiB, type=raid, name=daten
T
teile_da "$P"

echo "SCHRITT 2: Spiegel und Dateisysteme"
# Startbereich im Format 1.0: Die RAID-Angaben stehen hinten, das Startprogramm sieht ein normales ext4.
neu() { mdadm --create "/dev/md/$1" --name="$1" --homehost=nas --level=1 --raid-devices=2 --metadata="$2" --bitmap=internal --run "$3" missing 2>&1 | grep -v "started\|appears to\|metadata" || true; [ -e "/dev/md/$1" ] || stopp "Spiegel $1 fehlt."; }
neu start 1.0 "$(teil "$P" 1)"
neu system 1.2 "$(teil "$P" 2)"
neu daten 1.2 "$(teil "$P" 3)"
mke2fs -q -F -t ext4 -L nas-start /dev/md/start
mke2fs -q -F -t ext4 -L nas-system /dev/md/system
mke2fs -q -F -t ext4 -L nas-daten -m 1 /dev/md/daten

echo "SCHRITT 3: System kopieren"
mkdir -p "$N"; mount /dev/md/system "$N"
mkdir -p "$N/boot" "$N/srv/nas"
mount /dev/md/start "$N/boot"; mount /dev/md/daten "$N/srv/nas"
LIEFEN=$(for d in $DIENSTE; do systemctl -q is-active $d 2>/dev/null && echo $d; done || true)
[ -z "$LIEFEN" ] || systemctl stop $LIEFEN
# Aendert sich beim Lesen eine Datei (Protokolle), meldet tar 1. Das ist erlaubt, alles andere bricht ab.
kopiere() { { tar -C "$1" --one-file-system --warning=no-file-ignored --xattrs --xattrs-include='*' --acls --numeric-owner -cf - . || [ $? = 1 ]; } | tar -C "$2" --xattrs --xattrs-include='*' --acls --numeric-owner -xpf -; }
QUELLE=${QUELLE:-/}
kopiere "$QUELLE" "$N"
if mountpoint -q "${QUELLE%/}/srv/nas"; then kopiere "${QUELLE%/}/srv/nas" "$N/srv/nas"; fi

echo "SCHRITT 4: Start einrichten"
cat > "$N/etc/fstab" <<T
LABEL=nas-system /         ext4  noatime,errors=remount-ro  0 1
LABEL=nas-start  /boot     ext4  noatime,nofail             0 2
LABEL=nas-daten  /srv/nas  ext4  noatime,nofail             0 2
T
# AUTO -all: nur die drei eigenen Spiegel starten, fremde Platten in Ruhe lassen
{ printf 'HOMEHOST <system>\nMAILADDR root\nAUTO -all\n'; mdadm --detail --scan /dev/md/start /dev/md/system /dev/md/daten; } > "$N/etc/mdadm/mdadm.conf"
[ "$(grep -c '^ARRAY' "$N/etc/mdadm/mdadm.conf")" = 3 ] || stopp "mdadm.conf ist unvollstaendig."
# Verknuepfungen auf den neuesten Kernel im Startbereich, Debian pflegt sie bei Updates dort weiter
printf 'do_symlinks = yes\nlink_in_boot = yes\nrelative_links = yes\n' > "$N/etc/kernel-img.conf"
K=$(basename "$(readlink "$N/vmlinuz")"); K=${K#vmlinuz-}
[ -s "$N/boot/vmlinuz-$K" ] || stopp "Kernel $K fehlt."
rm -f "$N/vmlinuz" "$N/initrd.img" "$N/vmlinuz.old" "$N/initrd.img.old"
ln -sf "vmlinuz-$K" "$N/boot/vmlinuz"; ln -sf "initrd.img-$K" "$N/boot/initrd.img"
mkdir -p "$N/boot/extlinux"
cat > "$N/boot/extlinux/extlinux.conf" <<T
# Startet Debian von den Festplatten ueber das eigene Startprogramm (Stufe 2) im NAS
DEFAULT debian
LABEL debian
  LINUX /vmlinuz
  INITRD /initrd.img
  FDT /ds212p.dtb
  APPEND console=ttyS0,115200 pci=nomsi root=LABEL=nas-system
T
mount -t proc proc "$N/proc"; mount -t sysfs -o ro sys "$N/sys"; mount --bind /dev "$N/dev"
chroot "$N" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C update-initramfs -u -k "$K" | grep -v Generating || true

echo "SCHRITT 5: Nachpruefen"
fehler=0
ok() { if eval "$2" >/dev/null 2>&1; then echo "OK      $1"; else echo "FEHLER  $1"; fehler=$((fehler+1)); fi; }
chroot "$N" lsinitramfs "/boot/initrd.img-$K" > /tmp/umzug-initrd.txt
ok "Startsystem kennt den Spiegel" 'grep -q "etc/mdadm/mdadm.conf" /tmp/umzug-initrd.txt && grep -q "sbin/mdadm" /tmp/umzug-initrd.txt && grep -q "raid1.ko" /tmp/umzug-initrd.txt'
ok "Startsystem hat die richtigen Spiegel" 'chroot "$N" unmkinitramfs "/boot/initrd.img-$K" /tmp/umzug-initrd && cmp <(grep ^ARRAY "$N/etc/mdadm/mdadm.conf") <(grep ^ARRAY "$(find "$N/tmp/umzug-initrd" -path "*etc/mdadm/mdadm.conf" | head -1)")'
rm -rf "$N/tmp/umzug-initrd" /tmp/umzug-initrd.txt
ok "Flash-Treiber bleibt gesperrt" 'grep -q /bin/false "$N/etc/modprobe.d/kein-flash.conf"'
for d in vmlinuz initrd.img ds212p.dtb extlinux/extlinux.conf; do ok "Startbereich hat $d" '[ -s "$N/boot/$d" ]'; done
ok "Benutzer und Einstellungen gleich" 'diff -r "${QUELLE%/}/etc/nas-web" "$N/etc/nas-web" && cmp "${QUELLE%/}/etc/passwd" "$N/etc/passwd" && cmp "${QUELLE%/}/etc/shadow" "$N/etc/shadow"'
ok "Programme gleich" 'diff -rq --no-dereference "${QUELLE%/}/usr" "$N/usr"'
if mountpoint -q "${QUELLE%/}/srv/nas"; then ok "Dateien gleich" 'diff -r --no-dereference --exclude=lost+found "${QUELLE%/}/srv/nas" "$N/srv/nas"'; fi
sync
for m in dev proc sys srv/nas boot ""; do mountpoint -q "$N/$m" && umount "$N/$m"; done
for a in start system daten; do ok "Dateisystem $a" "e2fsck -fn /dev/md/$a"; done
[ $fehler = 0 ] || stopp "$fehler Pruefungen fehlgeschlagen. Karte stecken lassen."
echo "FERTIG: NAS ausschalten, Karte abziehen, wieder einschalten."
