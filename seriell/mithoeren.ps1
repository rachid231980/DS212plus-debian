# Hoert den seriellen Anschluss des NAS nur mit. Sendet nichts.
# Aufruf: powershell -ExecutionPolicy Bypass -File seriell\mithoeren.ps1 -Sekunden 300
param(
  [string]$Port = 'COM3',
  [int]$Baud = 115200,
  [int]$Sekunden = 300,
  [string]$Ordner = "$PSScriptRoot\..\seriell-log"
)
$ErrorActionPreference = 'Stop'

if ([IO.Ports.SerialPort]::GetPortNames() -notcontains $Port) {
  Write-Output "FEHLER: $Port ist nicht da. Steckt der Adapter im richtigen USB-Anschluss?"
  exit 2
}

New-Item -ItemType Directory -Force $Ordner | Out-Null
$datei = Join-Path $Ordner ("{0:yyyy-MM-dd_HH-mm-ss}.log" -f (Get-Date))

$sp = New-Object IO.Ports.SerialPort $Port, $Baud, 'None', 8, 'One'
$sp.Handshake = 'None'
$sp.DtrEnable = $false
$sp.RtsEnable = $false
$sp.ReadBufferSize = 1MB
$log = $null
$summe = 0
try {
  $sp.Open()
  $sp.DiscardInBuffer()
  # Ein haengender Adapter liefert mehr Zeichen, als die Leitung uebertragen kann.
  $probe = [Diagnostics.Stopwatch]::StartNew()
  Start-Sleep -Milliseconds 1000
  $rate = $sp.BytesToRead / $probe.Elapsed.TotalSeconds
  if ($rate -gt ($Baud / 10 * 1.2)) {
    Write-Output ("STOERUNG: {0:N0} Zeichen/s, moeglich sind {1:N0}. Adapter abziehen, neu einstecken, nochmal starten." -f $rate, ($Baud / 10))
    exit 3
  }
  $log = New-Object IO.FileStream $datei, 'Create', 'Write', 'ReadWrite'
  Write-Output "BEREIT: hoere $Port mit $Baud Baud fuer $Sekunden Sekunden, Protokoll: $datei"
  $uhr = [Diagnostics.Stopwatch]::StartNew()
  $puffer = New-Object byte[] 65536
  while ($uhr.Elapsed.TotalSeconds -lt $Sekunden) {
    $n = $sp.BytesToRead
    if ($n -gt 0) {
      $n = $sp.Read($puffer, 0, [Math]::Min($n, $puffer.Length))
      if ($summe -eq 0) { Write-Output ("ERSTE DATEN nach {0:N1} s" -f $uhr.Elapsed.TotalSeconds) }
      $log.Write($puffer, 0, $n)
      $log.Flush()
      $summe += $n
    } else {
      Start-Sleep -Milliseconds 20
    }
  }
} finally {
  if ($log) { $log.Dispose() }
  if ($sp.IsOpen) { $sp.Close() }
  $sp.Dispose()
}
Write-Output "FERTIG: $summe Bytes empfangen"
