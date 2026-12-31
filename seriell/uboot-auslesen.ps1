# Haelt den Bootloader des NAS an und liest seine Einstellungen aus.
# Sendet nur die Befehle aus der Liste $erlaubt. Schreibt nichts in den Flash.
# Aufruf: powershell -ExecutionPolicy Bypass -File seriell\uboot-auslesen.ps1
param(
  [string]$Port = 'COM3',
  [int]$Baud = 115200,
  [int]$WarteSekunden = 900,
  [string[]]$Befehle = @('version', 'printenv', 'help'),
  [string]$Ordner = "$PSScriptRoot\..\seriell-log",
  $TestPort = $null
)
$ErrorActionPreference = 'Stop'

$erlaubt = '^(version|printenv|bdinfo|help( [a-z0-9]+)?)$'
foreach ($b in $Befehle) {
  if ($b -cnotmatch $erlaubt) { Write-Output "FEHLER: Befehl nicht erlaubt: $b"; exit 2 }
}
if (-not $TestPort -and [IO.Ports.SerialPort]::GetPortNames() -notcontains $Port) {
  Write-Output "FEHLER: $Port ist nicht da."
  exit 2
}

New-Item -ItemType Directory -Force $Ordner | Out-Null
$datei = Join-Path $Ordner ("{0:yyyy-MM-dd_HH-mm-ss}_uboot.log" -f (Get-Date))
$latin1 = [Text.Encoding]::GetEncoding(28591)
$text = New-Object Text.StringBuilder
$log = $null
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

function Wait-Muster([string]$Muster, [int]$Ab, [int]$Ms) {
  if ($text.ToString($Ab, $text.Length - $Ab) -match $Muster) { return $true }
  $uhr = [Diagnostics.Stopwatch]::StartNew()
  while ($uhr.ElapsedMilliseconds -lt $Ms) {
    if (Read-Neu) {
      if ($text.ToString($Ab, $text.Length - $Ab) -match $Muster) { return $true }
    } else {
      Start-Sleep -Milliseconds 10
    }
  }
  return $false
}

function Send-Text([string]$Zeichen) {
  foreach ($z in $latin1.GetBytes($Zeichen)) {
    $sp.Write([byte[]]@($z), 0, 1)
    Start-Sleep -Milliseconds 5
  }
}

if ($TestPort) {
  $sp = $TestPort
} else {
  $sp = New-Object IO.Ports.SerialPort $Port, $Baud, 'None', 8, 'One'
  $sp.Handshake = 'None'
  $sp.DtrEnable = $false
  $sp.RtsEnable = $false
  $sp.ReadBufferSize = 1MB
}

$code = 0
try {
  if (-not $TestPort) {
    $sp.Open()
    $sp.DiscardInBuffer()
    $probe = [Diagnostics.Stopwatch]::StartNew()
    Start-Sleep -Milliseconds 1000
    if (($sp.BytesToRead / $probe.Elapsed.TotalSeconds) -gt ($Baud / 10 * 1.2)) {
      Write-Output 'STOERUNG: Der Adapter haengt. Abziehen, neu einstecken, nochmal starten.'
      exit 3
    }
  }
  $log = New-Object IO.FileStream $datei, 'Create', 'Write', 'ReadWrite'
  Write-Output "BEREIT: warte bis zu $WarteSekunden Sekunden auf den Start, Protokoll: $datei"

  if (-not (Wait-Muster 'stop autoboot' 0 ($WarteSekunden * 1000))) {
    Write-Output "ZEIT UM: kein Start gesehen, $($text.Length) Zeichen empfangen"
    $code = 5
  } else {
    $ab = $text.Length
    $da = $false
    for ($i = 1; $i -le 8 -and -not $da; $i++) {
      Send-Text ' '
      $da = Wait-Muster $prompt $ab 500
    }
    if (-not $da) {
      Write-Output 'NICHT ANGEHALTEN: Das NAS reagiert nicht auf Tasten, es startet normal weiter.'
      [void](Wait-Muster 'DiskStation login' $ab 60000)
      $code = 4
    } else {
      Write-Output "ANGEHALTEN nach $($i - 1) Tastendruck"
      foreach ($b in $Befehle) {
        $ab = $text.Length
        Send-Text "$b`r"
        if (Wait-Muster $prompt $ab 10000) {
          Write-Output "OK: $b ($($text.Length - $ab) Zeichen)"
        } else {
          Write-Output "KEINE ANTWORT: $b"
          $code = 6
        }
      }
    }
  }
} finally {
  if ($log) { $log.Dispose() }
  if (-not $TestPort) {
    if ($sp.IsOpen) { $sp.Close() }
    $sp.Dispose()
  }
}
Write-Output "FERTIG: $($text.Length) Zeichen, Code $code"
exit $code
