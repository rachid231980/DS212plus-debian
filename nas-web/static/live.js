// Holt das Kontrollzentrum alle 15 Sekunden neu, solange die Seite sichtbar ist.
async function refresh() {
  if (document.hidden) return;
  try {
    const res = await fetch(location.href);
    const next = new DOMParser().parseFromString(await res.text(), 'text/html');
    if (!next.getElementById('live')) return location.reload(); // Anmeldung abgelaufen
    for (const id of ['live', 'status']) {
      const old = document.getElementById(id);
      if (!old.contains(document.activeElement)) old.replaceWith(next.getElementById(id));
    }
  } catch {
    const p = document.getElementById('stand');
    p.textContent = 'Keine Verbindung zum NAS. Die Werte sind veraltet.';
    p.classList.add('alarm');
  }
}
setInterval(refresh, 15000);
document.addEventListener('visibilitychange', refresh);
