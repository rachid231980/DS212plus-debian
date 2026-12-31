# Startet Debian auf der DS212+ und liest Messwerte aus: ohne Zusatz nur im Arbeitsspeicher,
# mit -Stick vom USB-Stick (Abbild mit SERIELL_OFFEN=1 bauen, sonst fragt es nach einer Anmeldung). Alle Befehle stehen fest in diesem Skript. Keiner schreibt in
# den Flash oder auf Platten.
# Vorher in einem zweiten Fenster: nas-start senden ...
param(
  [Parameter(Mandatory)][string]$Nas,    # IP-Adresse fuer das NAS
  [Parameter(Mandatory)][string]$Pc,     # IP-Adresse dieses PCs, hier laeuft nas-start
  [Parameter(Mandatory)][string]$Router, # wird nur angepingt
  [string]$Port = 'COM3',
  [int]$Baud = 115200,
  [int]$WarteSekunden = 900,
  [string]$Ordner = "$PSScriptRoot\..\seriell-log",
  [switch]$Stick, # Debian vom USB-Stick starten
  [switch]$Stufe2, # eigenes U-Boot als zweite Startstufe im RAM pruefen, dann Debian von der Karte
  [switch]$Auto, # mit -Stufe2: nichts eingreifen, es muss von allein starten
  [switch]$Neustart, # der originale Bootloader steht schon an seiner Eingabe: von dort neu starten
  [switch]$Weiter, # Debian laeuft schon: nur ab der USB-Pruefung weitermachen
  $TestPort = $null
)
$ErrorActionPreference = 'Stop'
if ($Stufe2) { $Stick = $true }

$dateien = "$PSScriptRoot\..\debian-start\$(if ($Stufe2) { 'stufe2-senden' } elseif ($Stick) { 'stick-senden' } else { 'senden' })"
if ($Stufe2) {
  # Die Geraetebeschreibung liegt schon im RAM, falls das Netzwerk in Stufe 2 nicht geht.
  $laden = @(@('0x02c00000', 'ds212p.dtb'), @('0x02000000', 'stufe2.uImage'))
  $initrdBytes = 0
} else {
  $laden = @(@('0x02000000', 'uImage'), @('0x04000000', 'initrd'))
  $initrdBytes = (Get-Item "$dateien\initrd").Length
}
$bootargs = "console=ttyS0,115200 initrd=0x04000000,$initrdBytes pci=nomsi $(if ($Stick) { 'root=LABEL=nas-stick rootwait' } else { 'rdinit=/bin/sh' })"
$absturz = 'data abort|prefetch abort|undefined instruction'
$bereit = if ($Stick) { 'root@nas' } else { 'built-in shell|\n[^\n]{0,20}# $' }
$netz = [ordered]@{ ipaddr = $Nas; serverip = $Pc; netmask = '255.255.255.0' }
$linux = @(
  'mount -t proc proc /proc',
  'mount -t sysfs sysfs /sys',
  'mount -t devtmpfs dev /dev',
  'uname -a',
  'cat /proc/cmdline',
  "grep -E 'MemTotal|MemFree' /proc/meminfo",
  'head -n 12 /proc/cpuinfo',
  'cat /proc/device-tree/model',
  'cat /proc/mtd',
  "dmesg | grep -iE 'error|fail|warn|oops|L2|Memory:'",
  'modprobe mvmdio',
  'modprobe marvell',
  'modprobe mv643xx_eth',
  'ls /sys/bus/mdio_bus/devices',
  'ip link set eth0 up',
  'sleep 5',
  'cat /sys/class/net/eth0/carrier /sys/class/net/eth0/speed',
  "ip addr add $Nas/24 dev eth0",
  "ping -c 4 $Router",
  'modprobe ehci-orion',
  'modprobe xhci-pci',
  'sleep 4',
  'grep . /sys/bus/usb/devices/*/product',
  'dmesg | tail -n 45'
)

if ($Stick) {
  $linux = @(
    'export SYSTEMD_PAGER= SYSTEMD_COLORS=0 TERM=dumb',
    'systemctl is-system-running --wait',
    'systemctl --failed --no-legend --plain',
    'systemctl is-active nas-luefter smbd ssh wsdd2 avahi-daemon systemd-timesyncd',
    'uname -r; cat /etc/debian_version; date',
    'findmnt -rno TARGET,SOURCE,FSTYPE,OPTIONS -t ext4',
    'df -h / /srv/nas',
    'free -m',
    'ip -br addr',
    'cat /sys/class/net/e*/speed',
    "ping -c 3 $Router; curl -sI -m 8 http://deb.debian.org/debian/ | head -n 2; timedatectl | head -n 5",
    'ls /proc/mtd /dev/mtd*',
    'grep -H . /sys/class/hwmon/hwmon*/name /sys/class/hwmon/hwmon*/fan1_* /sys/class/hwmon/hwmon*/pwm1*',
    'sleep 20; top -b -n 2 -d 5 | grep -A 9 ^top | tail -n 10; cat /proc/loadavg',
    'cat /proc/interrupts',
    'systemd-analyze',
    'journalctl -b -p warning --no-pager | tail -n 50'
  )
}
if ($Weiter -and -not $Stick) { $linux = $linux[([array]::IndexOf($linux, 'modprobe ehci-orion'))..($linux.Count - 1)] }

$latin1 = [Text.Encoding]::GetEncoding(28591)
$text = New-Object Text.StringBuilder
$prompt = 'Marvell>>\s*$'

function Read-Neu {
  $n = $sp.BytesToRead
  if ($n -le 0) { return $false }
  $puffer = New-Object byte[] $n
  $n = $sp.Read($puffer, 0, $n)
  $log.Write($puffer, 0, $n)
  $log.Flush()
  [void]$text.Append($latin1.GetString($puffer, 0, $n))
  return $true
}

function Wait-Muster([string]$Muster, [int]$Ab, [double]$Sekunden, [string]$Abbruch = '') {
  $uhr = [Diagnostics.Stopwatch]::StartNew()
  $neu = $true
  while ($true) {
    if ($neu) {
      $teil = $text.ToString($Ab, $text.Length - $Ab)
      if ($teil -match $Muster) { return $true }
      if ($Abbruch -and $teil -match $Abbruch) { return $false }
    }
    if ($uhr.Elapsed.TotalSeconds -ge $Sekunden) { return $false }
    $neu = Read-Neu
    if (-not $neu) { Start-Sleep -Milliseconds 10 }
  }
}

function Send-Text([string]$Zeichen) {
  foreach ($z in $latin1.GetBytes($Zeichen)) {
    $sp.Write([byte[]]@($z), 0, 1)
    Start-Sleep -Milliseconds 5
  }
}

# Schickt einen Befehl an den Bootloader und wartet, bis er wieder bereit ist.
function Invoke-UBoot([string]$Befehl, [string]$Erwartet, [double]$Sekunden) {
  $ab = $text.Length
  Send-Text "$Befehl`r"
  $fertig = Wait-Muster $prompt $ab $Sekunden 'Retry count exceeded|TFTP error'
  if (-not $fertig) {
    Send-Text ([string][char]3)
    [void](Wait-Muster $prompt $text.Length 10)
  }
  $antwort = $text.ToString($ab, $text.Length - $ab)
  return ($fertig -and ($antwort -match $Erwartet))
}

function Stop-Mit([string]$Meldung, [int]$Nummer) {
  Write-Output $Meldung
  $script:code = $Nummer
}

# Nach einem Absturz startet der originale Bootloader neu. Dort anhalten, sonst sucht er das alte DSM.
function Stop-Absturz([int]$Ab) {
  $stelle = $Ab + [regex]::Match($text.ToString($Ab, $text.Length - $Ab), $absturz).Index
  if (Wait-Muster 'stop autoboot' $stelle 40) {
    for ($i = 1; $i -le 8; $i++) { Send-Text ' '; if (Wait-Muster 'Marvell>>\s*$' $stelle 0.5) { Write-Output 'Das NAS steht wieder beim originalen Bootloader.'; break } }
  }
}

function Start-Ablauf {
  if ($Weiter) { Start-Pruefung; return }
  if ($Neustart) {
    Send-Text "`r"
    if (-not (Wait-Muster 'Marvell>>\s*$' 0 5)) { Stop-Mit 'KEIN NEUSTART: der originale Bootloader steht nicht an seiner Eingabe' 15; return }
    Send-Text "reset`r"
  }
  if (-not (Wait-Muster 'stop autoboot' 0 $WarteSekunden)) { Stop-Mit "ZEIT UM: kein Start gesehen, $($text.Length) Zeichen" 5; return }
  $ab = $text.Length
  $da = $false
  for ($i = 1; $i -le 8 -and -not $da; $i++) { Send-Text ' '; $da = Wait-Muster $prompt $ab 0.5 }
  if (-not $da) { Stop-Mit 'NICHT ANGEHALTEN: Das NAS startet normal weiter.' 4; return }
  Write-Output 'OK: Start angehalten'

  foreach ($k in $netz.Keys) { [void](Invoke-UBoot "setenv $k $($netz[$k])" '.' 5) }
  [void](Invoke-UBoot "setenv bootargs $bootargs" '.' 5)
  $ab = $text.Length
  [void](Invoke-UBoot 'printenv' '.' 10)
  $env = $text.ToString($ab, $text.Length - $ab) -split "`r?`n"
  $soll = @($netz.Keys | ForEach-Object { "$_=$($netz[$_])" }) + "bootargs=$bootargs"
  $fehlt = @($soll | Where-Object { $env -notcontains $_ })
  if ($fehlt.Count) { Stop-Mit "FALSCHE EINSTELLUNG: $($fehlt -join ' | ')" 6; return }
  Write-Output 'OK: Einstellungen im RAM stimmen'

  if (Invoke-UBoot "ping $Router" 'is alive' 30) { Write-Output 'OK: Router antwortet' } else { Write-Output 'HINWEIS: Router antwortet dem Bootloader nicht' }
  foreach ($d in $laden) {
    $bytes = (Get-Item "$dateien\$($d[1])").Length
    $ok = $false
    for ($i = 1; $i -le 2 -and -not $ok; $i++) { $ok = Invoke-UBoot "tftpboot $($d[0]) $($d[1])" "Bytes transferred = $bytes\b" 180 }
    if (-not $ok) { Stop-Mit "NICHT GELADEN: $($d[1])" 7; return }
    Write-Output "OK: $($d[1]) geladen, $bytes Bytes"
  }

  $ab = $text.Length
  if ($Stufe2) {
    # Genau der Aufruf, den der originale Bootloader spaeter selbst macht, nur aus dem RAM.
    Send-Text "bootm 0x02000000 F8280000`r"
    $da = Wait-Muster 'Stufe 2\s[\s\S]*stop autoboot' $ab 60 "Bad (Magic|Header|Data)|$absturz"
    if ($text.ToString($ab, $text.Length - $ab) -match $absturz) { Stop-Mit 'ABSTURZ: Stufe 2 startet, bricht aber ab' 16; Stop-Absturz $ab; return }
    if (-not $da) { Stop-Mit 'KEINE STUFE 2: das eigene U-Boot meldet sich nicht' 12; return }
    Write-Output 'OK: Stufe 2 laeuft'
    if (-not $Auto) {
      $script:geladen = $false
      Start-VonHand
      if (-not $geladen) { return }
    }
    $ab = $text.Length # sonst zaehlt eine alte Eingabezeile als Abbruch
  } else {
    Send-Text "bootm 0x02000000`r"
  }
  if (-not (Wait-Muster 'Linux version 6\.' $ab $(if ($Stufe2) { 150 } else { 60 }) "Bad (Magic|Header|Data)|DS212p> `$|$absturz")) {
    if ($text.ToString($ab, $text.Length - $ab) -match $absturz) { Stop-Mit 'ABSTURZ: Stufe 2 bricht beim Laden ab' 16; Stop-Absturz $ab } else { Stop-Mit 'KEIN KERNEL: nach bootm kam keine Meldung von Debian' 8 }
    return
  }
  Write-Output 'OK: Debian-Kernel laeuft'
  [void](Wait-Muster $bereit $ab 300 'Kernel panic|Give root password|\(initramfs\)')
  Start-Pruefung
}

# Stufe 2 Schritt fuer Schritt: nur lesen und in den RAM laden.
function Start-VonHand {
  $script:prompt = 'DS212p>\s*$'
  $ab = $text.Length
  $da = $false
  for ($i = 1; $i -le 8 -and -not $da; $i++) { Send-Text ' '; $da = Wait-Muster $prompt $ab 0.5 }
  if (-not $da) { Stop-Mit 'STUFE 2 NICHT ANGEHALTEN' 13; return }
  foreach ($b in 'version', 'bdinfo', 'mii device', 'usb start', 'usb storage') {
    if (Invoke-UBoot $b '.' 60) { Write-Output "GESENDET: $b" }
  }
  foreach ($k in $netz.Keys) { [void](Invoke-UBoot "setenv $k $($netz[$k])" '.' 5) }
  Write-Output $(if (Invoke-UBoot "ping $Router" 'is alive' 30) { 'OK: Netzwerk geht auch in Stufe 2' } else { 'HINWEIS: kein Netzwerk in Stufe 2, fuer den Start nicht noetig' })
  $karte = $null
  foreach ($i in 0..3) { if ($null -eq $karte -and (Invoke-UBoot "ls usb ${i}:1 /boot" 'vmlinuz-6' 30)) { $karte = $i } }
  if ($null -eq $karte) { Stop-Mit 'KARTE NICHT LESBAR: Stufe 2 findet /boot nicht' 14; return }
  Write-Output "OK: Karte gefunden, usb $karte"
  if (-not (Invoke-UBoot "load usb ${karte}:1 0x800000 /vmlinuz" '\d{7} bytes read' 120)) { Stop-Mit 'KERNEL NICHT LESBAR' 14; return }
  if (-not (Invoke-UBoot "load usb ${karte}:1 0x3000000 /initrd.img" '\d{8} bytes read' 180)) { Stop-Mit 'INITRD NICHT LESBAR' 14; return }
  Write-Output 'OK: Kernel und Startdateien von der Karte geladen'
  [void](Invoke-UBoot 'setenv bootargs console=ttyS0,115200 pci=nomsi root=LABEL=nas-stick rootwait' '.' 5)
  Send-Text ('bootz 0x800000 0x3000000:$' + "{filesize} 0x2c00000`r")
  $script:geladen = $true
}

function Start-Pruefung {
  $da = $false
  for ($i = 1; $i -le 6 -and -not $da; $i++) {
    $ab2 = $text.Length
    Send-Text "echo DA-`$((40+2))`r"
    $da = Wait-Muster 'DA-42' $ab2 4
  }
  if (-not $da) { Stop-Mit 'KEINE EINGABEZEILE: der Kernel laeuft, die Shell antwortet nicht' 9; return }
  Write-Output 'OK: Eingabezeile da'

  $nr = 0
  foreach ($b in $linux) {
    $nr++
    $ab = $text.Length
    Send-Text "$b; echo ENDE-$nr-`$?`r"
    if (Wait-Muster "ENDE-$nr-\d+" $ab $(if ($Stick) { 180 } else { 40 })) {
      $m = [regex]::Match($text.ToString($ab, $text.Length - $ab), "ENDE-$nr-(\d+)")
      Write-Output ("{0}: {1}" -f $(if ($m.Groups[1].Value -eq '0') { 'OK' } else { "CODE $($m.Groups[1].Value)" }), $b)
    } else {
      Stop-Mit "KEINE ANTWORT: $b" 10
      return
    }
  }
}

if (-not $TestPort) {
  if ([IO.Ports.SerialPort]::GetPortNames() -notcontains $Port) { Write-Output "FEHLER: $Port ist nicht da."; exit 2 }
  if (-not $Weiter -and -not (Get-NetUDPEndpoint -LocalAddress $netz.serverip -LocalPort 69 -ErrorAction SilentlyContinue)) { Write-Output 'FEHLER: nas-start sendet nicht.'; exit 2 }
}
New-Item -ItemType Directory -Force $Ordner | Out-Null
$datei = Join-Path $Ordner ("{0:yyyy-MM-dd_HH-mm-ss}_debian.log" -f (Get-Date))
$code = 0
$log = $null
if ($TestPort) {
  $sp = $TestPort
} else {
  $sp = New-Object IO.Ports.SerialPort $Port, $Baud, 'None', 8, 'One'
  $sp.Handshake = 'None'
  $sp.DtrEnable = $false
  $sp.RtsEnable = $false
  $sp.ReadBufferSize = 1MB
}
try {
  if (-not $TestPort) {
    $sp.Open()
    $sp.DiscardInBuffer()
    Start-Sleep -Milliseconds 1000
    if ($sp.BytesToRead -gt ($Baud / 10 * 1.2)) { Write-Output 'STOERUNG: Der Adapter haengt. Neu einstecken.'; exit 3 }
  }
  $log = New-Object IO.FileStream $datei, 'Create', 'Write', 'ReadWrite'
  Write-Output "BEREIT: warte bis zu $WarteSekunden Sekunden, Protokoll: $datei"
  Start-Ablauf
  [void](Wait-Muster 'NIE' $text.Length 2)
} catch [IO.IOException], [UnauthorizedAccessException], [InvalidOperationException] {
  Write-Output "ADAPTER WEG: Verbindung zu $Port abgerissen. $($_.Exception.Message)"
  $code = 11
} finally {
  if ($log) { $log.Dispose() }
  if (-not $TestPort) {
    try { $sp.Close(); $sp.Dispose() } catch { Write-Output "ADAPTER WEG: $Port liess sich nicht sauber schliessen"; $code = 11 }
  }
}
Write-Output "FERTIG: $($text.Length) Zeichen, Code $code"
exit $code
