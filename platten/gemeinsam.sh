# Gemeinsame Teile von umzug.sh und spiegel.sh. PROBE=1 nimmt nur Schleifengeraete zum Ueben.
PROBE=${PROBE:-}
stopp() { echo "ABGEBROCHEN: $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || stopp "nur als root"

teil() { case $1 in *[0-9]) echo "$1p$2";; *) echo "$1$2";; esac; }
seriennummer() { if [ -n "$PROBE" ]; then basename "$(losetup -nO BACK-FILE "$1")" .img; else lsblk -dno SERIAL "$1" | tr -d ' '; fi; }
kandidaten() {
  if [ -n "$PROBE" ]; then losetup -nO NAME,BACK-FILE | awk '$2 ~ /^\/root\/uebung\//{print $1}'
  else lsblk -dnpo NAME,TYPE,TRAN | awk '$2=="disk" && $3!="usb"{print $1}'; fi
}
liste() {
  local p n=0
  for p in $(kandidaten); do n=$((n+1)); echo "$p  $(( $(blockdev --getsize64 "$p") / 1000000000 )) GB  Seriennummer $(seriennummer "$p")  $(lsblk -dno MODEL "$p")"; done
  [ $n -gt 0 ] || echo "Keine eingebaute Platte gefunden."
}
# Die ganze Seriennummer ist Pflicht, damit nie die falsche Platte getroffen wird.
finde() {
  local p treffer=()
  for p in $(kandidaten); do [ "$(seriennummer "$p")" = "$1" ] && treffer+=("$p"); done
  [ ${#treffer[@]} = 1 ] || stopp "${#treffer[@]} Platten mit der Seriennummer $1."
  echo "${treffer[0]}"
}
beschreibe() {
  echo "Platte: $1, $(( $(blockdev --getsize64 "$1") / 1000000000 )) GB, Seriennummer $(seriennummer "$1")"
  echo "Darauf liegt jetzt:"; lsblk -no NAME,SIZE,FSTYPE,LABEL "$1" | sed 's/^/  /'
  [ -n "$PROBE" ] && return
  smartctl -H "$1" | grep -E "overall|result" || true
  smartctl -A "$1" | awk '$1 ~ /^(5|197|198|199|200)$/{print "  Wert " $1 " " $2 ": " $10}'
}
teile() { lsblk -nrpo NAME,TYPE "$1" | awk '$2=="part"{print $1}' | sort -u; }
# Spiegel auf dieser Platte, auch halbe und stehende (die nennt lsblk nicht als raid)
spiegel_auf() {
  local t h
  for t in "$1" $(teile "$1"); do for h in /sys/class/block/"${t#/dev/}"/holders/md*; do [ -e "$h" ] && echo "/dev/$(basename "$h")"; done; done | sort -u
}
neuer_spiegel() { local t; for t in $(teile "$1"); do mdadm --examine --export "$t" 2>/dev/null | grep -qE '^MD_NAME=(nas:)?(start|system|daten)$' && return 0; done; return 1; }
eigener() { local a; for a in start system daten; do [ "$(readlink -f "/dev/md/$a")" != "$1" ] || { echo $a; return 0; }; done; return 1; }
# Nichts, was gerade benutzt wird. Alte, von selbst gestartete Spiegel ohne Benutzer sind erlaubt.
# Die Spiegel des laufenden Systems prueft das jeweilige Skript selbst.
pruefe_frei() {
  local n t m
  while read -r n t m; do
    [ -z "$m" ] || eigener "$n" >/dev/null || stopp "Von dieser Platte ist etwas in Benutzung: $n"
  done < <(lsblk -nrpo NAME,TYPE,MOUNTPOINTS "$1")
}
# Haelt alte Spiegel an, aber nie den laufenden des NAS
halte_an() {
  local a
  if a=$(eigener "$1"); then stopp "$1 ist der laufende Spiegel $a, der bleibt an."; fi
  mdadm --stop "$1"
}
leere() {
  local m t
  for m in $(spiegel_auf "$1"); do halte_an "$m"; done
  for t in $(teile "$1"); do mdadm --zero-superblock "$t" 2>/dev/null || true; wipefs -qa "$t"; done
  wipefs -qa "$1"
}
teile_da() {
  local i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    udevadm settle 2>/dev/null || true
    [ -b "$(teil "$1" 3)" ] && return 0
    [ -n "$PROBE" ] && losetup -c "$1" && partx -u "$1" 2>/dev/null
    sleep 1
  done
  stopp "Die neue Aufteilung erscheint nicht."
}
