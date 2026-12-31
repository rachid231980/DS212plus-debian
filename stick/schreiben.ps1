# Schreibt das Debian-Abbild auf den USB-Stick und liest es zur Kontrolle zurueck.
# LOESCHT DEN STICK. Braucht Administratorrechte.
# Groesse und Kennung muessen genau zu dem Stick passen, der geloescht werden darf (Get-Disk zeigt sie).
param(
  [Parameter(Mandatory)][int]$Nummer,
  [Parameter(Mandatory)][string]$Kennung,   # UniqueId laut Get-Disk
  [Parameter(Mandatory)][long]$Groesse,     # Size laut Get-Disk
  [Parameter(Mandatory)][string]$Abbild,
  [Parameter(Mandatory)][string]$Sha256,
  [Parameter(Mandatory)][string]$Protokoll,
  [switch]$NurPruefen                       # alle Kontrollen, aber nichts schreiben
)
$ErrorActionPreference = 'Stop'
function Melde([string]$t) { "{0:HH:mm:ss} {1}" -f (Get-Date), $t | Out-File $Protokoll -Append -Encoding utf8 }

function Test-Ziel($d) {
  if (-not $d) { return "Laufwerk $Nummer gibt es nicht" }
  if ($d.BusType -ne 'USB') { return "Laufwerk $Nummer haengt nicht an USB, sondern an $($d.BusType)" }
  if ($d.IsBoot -or $d.IsSystem) { return "Laufwerk $Nummer gehoert zu Windows" }
  if ($d.UniqueId.Trim() -ne $Kennung.Trim()) { return 'Die Kennung passt nicht zum freigegebenen Stick' }
  if ($d.Size -ne $Groesse) { return "Die Groesse passt nicht: $($d.Size)" }
  if ($d.Size -gt 300GB) { return 'Das Laufwerk ist groesser als 300 GB, das ist kein Stick' }
  if ($d.Size -lt (Get-Item $Abbild).Length) { return 'Der Stick ist zu klein' }
  return ''
}

Add-Type -TypeDefinition @'
using System; using System.ComponentModel; using System.Runtime.InteropServices; using System.Collections.Generic; using Microsoft.Win32.SafeHandles;
public class Roh : IDisposable {
  [DllImport("kernel32", SetLastError = true, CharSet = CharSet.Unicode)] static extern SafeFileHandle CreateFile(string n, uint a, uint s, IntPtr p, uint d, uint f, IntPtr t);
  [DllImport("kernel32", SetLastError = true)] static extern bool WriteFile(SafeFileHandle h, IntPtr b, int n, out int w, IntPtr o);
  [DllImport("kernel32", SetLastError = true)] static extern bool ReadFile(SafeFileHandle h, IntPtr b, int n, out int r, IntPtr o);
  [DllImport("kernel32", SetLastError = true)] static extern bool SetFilePointerEx(SafeFileHandle h, long p, IntPtr n, uint m);
  [DllImport("kernel32", SetLastError = true)] static extern bool DeviceIoControl(SafeFileHandle h, uint c, IntPtr i, int il, [Out] int[] o, int ol, out int r, IntPtr v);
  [DllImport("kernel32", SetLastError = true)] static extern IntPtr VirtualAlloc(IntPtr a, IntPtr n, uint t, uint p);
  const int Stueck = 1048576;
  static readonly IntPtr puffer = VirtualAlloc(IntPtr.Zero, (IntPtr)Stueck, 0x3000, 4);
  static readonly List<SafeFileHandle> sperren = new List<SafeFileHandle>();
  SafeFileHandle h;
  public int Oeffnen(string pfad, uint art) {
    h = CreateFile(pfad, 0xC0000000, 3, IntPtr.Zero, 3, art, IntPtr.Zero);
    return h.IsInvalid ? Marshal.GetLastWin32Error() : 0;
  }
  // 0 heisst geklappt, sonst der Fehlercode von Windows.
  public int Schreiben(long pos, byte[] d, int n) {
    for (int o = 0; o < n; o += Stueck) {
      int m = Math.Min(Stueck, n - o), w;
      Marshal.Copy(d, o, puffer, m);
      if (!SetFilePointerEx(h, pos + o, IntPtr.Zero, 0)) return Marshal.GetLastWin32Error();
      if (!WriteFile(h, puffer, m, out w, IntPtr.Zero)) return Marshal.GetLastWin32Error();
      if (w != m) return -1;
    }
    return 0;
  }
  public int Lesen(long pos, byte[] d, int n) {
    for (int o = 0; o < n; o += Stueck) {
      int m = Math.Min(Stueck, n - o), r;
      if (!SetFilePointerEx(h, pos + o, IntPtr.Zero, 0)) return Marshal.GetLastWin32Error();
      if (!ReadFile(h, puffer, m, out r, IntPtr.Zero)) return Marshal.GetLastWin32Error();
      if (r != m) return -1;
      Marshal.Copy(puffer, d, o, m);
    }
    return 0;
  }
  public static bool Gleich(byte[] a, byte[] b, int n) { for (int i = 0; i < n; i++) if (a[i] != b[i]) return false; return true; }
  // Sperrt nur Laufwerksbuchstaben, die auf genau diesem Laufwerk liegen, und haelt die Sperre bis zum Ende.
  public static string Sperren(int nummer) {
    string s = "";
    for (char c = 'A'; c <= 'Z'; c++) {
      SafeFileHandle v = CreateFile("\\\\.\\" + c + ":", 0xC0000000, 3, IntPtr.Zero, 3, 0, IntPtr.Zero);
      if (v.IsInvalid) continue;
      int r; int[] nr = new int[3];
      if (!DeviceIoControl(v, 0x2D1080, IntPtr.Zero, 0, nr, 12, out r, IntPtr.Zero) || nr[0] != 7 || nr[1] != nummer) { v.Dispose(); continue; }
      int l = DeviceIoControl(v, 0x90018, IntPtr.Zero, 0, null, 0, out r, IntPtr.Zero) ? 0 : Marshal.GetLastWin32Error();
      int d = l != 0 ? -1 : DeviceIoControl(v, 0x90020, IntPtr.Zero, 0, null, 0, out r, IntPtr.Zero) ? 0 : Marshal.GetLastWin32Error();
      s += c + ": sperren " + l + ", aushaengen " + d + " ";
      sperren.Add(v);
    }
    return s == "" ? "kein Buchstabe auf diesem Laufwerk" : s;
  }
  public void Dispose() { if (h != null) h.Dispose(); }
}
'@

$ziel = $null; $quelle = $null; $gesperrt = $false
try {
  Melde "START Laufwerk $Nummer, Abbild $Abbild"
  if ((Get-FileHash $Abbild -Algorithm SHA256).Hash -ne $Sha256) { throw 'Das Abbild ist beschaedigt, die Pruefsumme passt nicht' }
  $fehler = Test-Ziel (Get-Disk -Number $Nummer -ErrorAction SilentlyContinue)
  if ($fehler) { throw $fehler }
  if ($NurPruefen) { Melde 'FERTIG nur geprueft, nichts geschrieben'; exit 0 }

  $disk = Get-Disk -Number $Nummer
  if ($disk.IsReadOnly) { throw 'Der Stick ist schreibgeschuetzt' }
  if ($disk.PartitionStyle -ne 'RAW') { Clear-Disk -Number $Nummer -RemoveData -RemoveOEM -Confirm:$false }
  # Zwischen Loeschen und Schreiben koennte jemand umstecken.
  $fehler = Test-Ziel (Get-Disk -Number $Nummer)
  if ($fehler) { throw $fehler }
  Melde 'GELOESCHT'

  [long]$block = 4MB  # long, sonst scheitert Min() bei mehr als 2 GB
  $puffer = New-Object byte[] $block
  $kontrolle = New-Object byte[] $block
  $quelle = [IO.File]::OpenRead($Abbild)
  $laenge = $quelle.Length
  if ($laenge % 1MB) { throw 'Das Abbild hat eine krumme Groesse' }
  $pfad = "\\.\PhysicalDrive$Nummer"

  # Jeder Weg schreibt eine Probe hinter die Aufteilung und liest sie zurueck. Der erste, der klappt, wird benutzt.
  $quelle.Position = $block
  [void]$quelle.Read($puffer, 0, $block)
  foreach ($weg in @(
      @{ Name = 'einfach'; Sperren = $false; Art = 0 },
      @{ Name = 'direkt'; Sperren = $false; Art = 0x20000000 },
      @{ Name = 'gesperrt'; Sperren = $true; Art = 0 },
      @{ Name = 'gesperrt und direkt'; Sperren = $true; Art = 0x20000000 })) {
    if ($weg.Sperren -and -not $gesperrt) { $gesperrt = $true; Melde "SPERREN $([Roh]::Sperren($Nummer))" }
    $z = New-Object Roh
    $code = $z.Oeffnen($pfad, $weg.Art)
    if ($code) { Melde "WEG $($weg.Name): Oeffnen abgelehnt, Code $code"; continue }
    $code = $z.Schreiben($block, $puffer, 1MB)
    if (-not $code) {
      $code = $z.Lesen($block, $kontrolle, 1MB)
      if (-not $code -and -not [Roh]::Gleich($puffer, $kontrolle, 1MB)) { $code = 'falscher Inhalt' }
    }
    Melde "WEG $($weg.Name): $(if ($code) { "abgelehnt, Code $code" } else { 'klappt' })"
    if (-not $code) { $ziel = $z; break }
    $z.Dispose()
  }
  if (-not $ziel) { throw 'Der Stick nimmt keine Daten an' }

  # Den Anfang mit der Aufteilung zuletzt, sonst greift Windows mittendrin auf den Stick zu.
  $stellen = @(for ($p = [long]$block; $p -lt $laenge; $p += $block) { $p }) + 0L
  $i = 0
  foreach ($p in $stellen) {
    $n = [int][Math]::Min($block, $laenge - $p)
    $quelle.Position = $p
    $gelesen = 0
    while ($gelesen -lt $n) { $gelesen += $quelle.Read($puffer, $gelesen, $n - $gelesen) }
    $code = $ziel.Schreiben($p, $puffer, $n)
    if ($code) { throw "Schreiben bei $p abgelehnt, Code $code" }
    if (++$i % 64 -eq 0) { Melde ("GESCHRIEBEN {0:N0} %" -f (100 * $i / $stellen.Count)) }
  }
  Melde 'GESCHRIEBEN alles'

  $sha = [Security.Cryptography.SHA256]::Create()
  for ($p = 0L; $p -lt $laenge; $p += $n) {
    $n = [int][Math]::Min($block, $laenge - $p)
    $code = $ziel.Lesen($p, $kontrolle, $n)
    if ($code) { throw "Zuruecklesen bei $p abgelehnt, Code $code" }
    [void]$sha.TransformBlock($kontrolle, 0, $n, $null, 0)
  }
  [void]$sha.TransformFinalBlock($kontrolle, 0, 0)
  $ist = [BitConverter]::ToString($sha.Hash) -replace '-', ''
  if ($ist -ne $Sha256) { throw 'KONTROLLE FEHLGESCHLAGEN: Auf dem Stick steht etwas anderes als im Abbild' }
  Melde 'FERTIG Stick beschrieben, Kontrolle stimmt'
} catch {
  Melde "FEHLER $($_.Exception.Message)"
  exit 1
} finally {
  if ($ziel) { $ziel.Dispose() }
  if ($quelle) { $quelle.Dispose() }
}
