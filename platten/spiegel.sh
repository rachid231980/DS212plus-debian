#!/bin/bash
# Nimmt eine Platte in den Spiegel auf: die zweite nach dem Umzug oder spaeter eine Ersatzplatte.
# Laeuft als root auf dem NAS, waehrend es von der anderen Platte laeuft. DIE GEWAEHLTE PLATTE WIRD GELOESCHT.
#   bash spiegel.sh                       zeigt die Platten
#   bash spiegel.sh SERIENNUMMER          zeigt, was passieren wuerde, aendert nichts
#   bash spiegel.sh SERIENNUMMER --loeschen   macht es
set -euo pipefail
export LC_ALL=C
. "$(dirname "$0")/gemeinsam.sh"

SN=${1:-}; TUN=${2:-}
[ -n "$SN" ] || { liste; exit 0; }
[ -z "$TUN" ] || [ "$TUN" = --loeschen ] || stopp "unbekannte Angabe: $TUN"
P=$(finde "$SN")
beschreibe "$P"
pruefe_frei "$P"

drin() { mdadm --detail "/dev/md/$1" | awk '{print $NF}' | grep -qx "$2"; }
# Die laufende Platte finden: Teil 1 bis 3 muessen gesund in start, system, daten stecken.
# Die neue Platte darf von einem abgebrochenen Versuch schon teilweise drin sein.
QUELLE_P=
fertig=0
nr=0
for a in start system daten; do
  nr=$((nr+1))
  [ -e "/dev/md/$a" ] || stopp "Spiegel $a laeuft nicht."
  gesund=$(mdadm --detail "/dev/md/$a" | awk '/active sync/{print $NF}')
  da=$(echo "$gesund" | grep -vx "$(teil "$P" $nr)" || true)
  [ -n "$da" ] || stopp "Im Spiegel $a arbeitet keine andere gesunde Platte. $SN ist die laufende Platte."
  [ "$(echo "$da" | grep -c .)" = 1 ] || stopp "Spiegel $a ist schon mit zwei anderen Platten vollstaendig."
  [ "$da" = "$gesund" ] || fertig=$((fertig+1))
  h=$(lsblk -dnpo PKNAME "$da")
  [ "$da" = "$(teil "$h" $nr)" ] || stopp "Spiegel $a liegt nicht wie erwartet auf $da."
  [ -z "$QUELLE_P" ] || [ "$QUELLE_P" = "$h" ] || stopp "Die Spiegel liegen auf verschiedenen Platten."
  QUELLE_P=$h
done
[ $fertig -lt 3 ] || { echo "Diese Platte ist schon vollstaendig im Spiegel. Nichts zu tun."; exit 0; }
if neuer_spiegel "$P"; then echo "HINWEIS: Diese Platte war schon einmal im Spiegel. Es gilt der Stand der laufenden Platte."; fi
echo "Laufende Platte: $QUELLE_P, Seriennummer $(seriennummer "$QUELLE_P")"
ENDE=$(sfdisk -d "$QUELLE_P" | sed -n 's/.*start= *\([0-9]*\), size= *\([0-9]*\).*/\1 \2/p' | tail -1 | { read -r s g; echo $((s+g+34)); })
[ "$(( $(blockdev --getsize64 "$P") / 512 ))" -ge "$ENDE" ] || stopp "Die neue Platte ist zu klein."
if [ -z "$TUN" ]; then
  echo "NUR ANGESEHEN: nichts geaendert. Mit --loeschen wird $SN geloescht und aufgenommen."
  exit 0
fi

echo "SCHRITT 1: Platte aufteilen wie die laufende"
nr=0
for a in start system daten; do
  nr=$((nr+1))
  # Direkt nach dem Start ist ein Spiegel halb gesperrt (auto-read-only), Aufnehmen scheitert dann mit "busy".
  mdadm -q --readwrite "/dev/md/$a" 2>/dev/null || true
  # Rest eines abgebrochenen Versuchs austragen
  if drin "$a" "$(teil "$P" $nr)"; then mdadm -q "/dev/md/$a" --fail "$(teil "$P" $nr)"; sleep 1; mdadm -q "/dev/md/$a" --remove "$(teil "$P" $nr)"; fi
done
leere "$P"
sfdisk -d "$QUELLE_P" | grep -vE '^(label-id|device|last-lba|first-lba):' | sed -E 's/, uuid=[0-9A-Fa-f-]+//; s#^/dev/[^ ]+ : ##' | sfdisk -q "$P"
teile_da "$P"
echo "SCHRITT 2: In den Spiegel aufnehmen"
# Klappt es nicht gleich, aufraeumen und noch einmal, bis die Platte wirklich im richtigen Spiegel steckt.
aufnehmen() {
  local v m
  for v in 1 2 3 4 5 6; do
    udevadm settle 2>/dev/null || true
    drin "$1" "$2" && return 0
    for m in $(ls "/sys/class/block/$(basename "$2")/holders"); do halte_an "/dev/$m"; done
    [ $v = 1 ] || { echo "  $1: Versuch $v"; mdadm -q --zero-superblock "$2" 2>/dev/null || true; udevadm settle 2>/dev/null || true; }
    mdadm -q "/dev/md/$1" --add "$2" || sleep 1
  done
  drin "$1" "$2" || stopp "$2 laesst sich nicht in den Spiegel $1 aufnehmen."
}
nr=0
for a in start system daten; do
  nr=$((nr+1))
  # Eine ausgefallene, nicht mehr vorhandene Platte austragen
  mdadm -q "/dev/md/$a" --remove failed 2>/dev/null || true
  mdadm -q "/dev/md/$a" --remove detached 2>/dev/null || true
  aufnehmen "$a" "$(teil "$P" $nr)"
done
sleep 2; cat /proc/mdstat
echo "FERTIG: Der Abgleich laeuft im Hintergrund, bei 2 TB mehrere Stunden. Das NAS ist dabei normal benutzbar."
