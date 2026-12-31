# Spielt eine neue Version der Oberflaeche ueber das Netzwerk auf das NAS, ohne serielles Kabel.
# Braucht den Schluessel ~\.ssh\id_ed25519_nas. Dateien, Benutzer und Freigaben bleiben unberuehrt.
param(
  [Parameter(Mandatory)][string]$Nas,   # IP-Adresse des NAS
  [string]$Datei = "$PSScriptRoot\nas-web-arm"
)
$ErrorActionPreference = 'Stop'
$o = @('-i', "$HOME\.ssh\id_ed25519_nas", '-o', 'IdentitiesOnly=yes', '-o', "UserKnownHostsFile=$HOME\.ssh\known_hosts_nas",
  '-o', 'StrictHostKeyChecking=yes', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=8')

$strom = [IO.File]::OpenRead((Resolve-Path $Datei))
$kopf = New-Object byte[] 20
[void]$strom.Read($kopf, 0, 20)
$strom.Dispose()
if ($kopf[0] -ne 0x7F -or $kopf[1] -ne 0x45 -or $kopf[18] -ne 40) { Write-Output 'ABGELEHNT: Das ist kein Programm fuer das NAS (ARM).'; exit 2 }

$summe = (Get-FileHash $Datei -Algorithm SHA256).Hash.ToLower()
scp -q @o $Datei "root@${Nas}:/usr/local/bin/nas-web.neu"
if ($LASTEXITCODE) { Write-Output 'FEHLER: Das NAS ist nicht erreichbar oder nimmt den Schluessel nicht an.'; exit 1 }
scp -q @o "$PSScriptRoot\einspielen.sh" "root@${Nas}:/run/einspielen.sh"
if ($LASTEXITCODE) { Write-Output 'FEHLER: Uebertragung abgebrochen.'; exit 1 }
ssh @o "root@$Nas" "sh /run/einspielen.sh $summe"
exit $LASTEXITCODE
