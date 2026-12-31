# Startet die Demo auf http://127.0.0.1:8137 (nur auf diesem PC erreichbar).
# Demo-Passwort: demo-nur-lokal  (gilt nur hier, nie auf dem NAS verwenden)
Set-Location $PSScriptRoot
$env:Path = [Environment]::GetEnvironmentVariable('Path','Machine') + ';' + [Environment]::GetEnvironmentVariable('Path','User')

New-Item -ItemType Directory -Force demo\konfig, demo\daten\Fotos\2026 | Out-Null
if (-not (Test-Path demo\daten\Fotos\2026\Beispiel.txt)) {
    Set-Content demo\daten\Fotos\2026\Beispiel.txt 'Beispieldatei'
    Set-Content demo\daten\Liesmich.txt 'Beispieldatei'
}
go build -o demo\nas-web.exe .
if ($LASTEXITCODE) { exit 1 }
'demo-nur-lokal' | .\demo\nas-web.exe -konfig demo\konfig -passwort
.\demo\nas-web.exe -demo -daten demo\daten -konfig demo\konfig -samba demo\konfig -adresse 127.0.0.1:8137
