// Hält die Karte des USB-Kopierers aktuell: beim Kopieren jede Sekunde, sonst alle 5.
const card = () => document.getElementById('usb');
const states = (el) => [...el.querySelectorAll('[data-state]')].map((s) => s.dataset.state).join('|');
async function look() {
  let wait = 5000;
  try {
    if (!document.hidden) {
      const res = await fetch('/usb');
      const next = new DOMParser().parseFromString(await res.text(), 'text/html').getElementById('usb');
      if (!next) return; // Anmeldung abgelaufen
      if (states(next) !== states(card())) {
        const moving = (el) => /verschieben-\S+ (laeuft|wartet)/.test(states(el));
        const done = moving(card()) && !moving(next);
        card().replaceWith(next);
        if (done) document.dispatchEvent(new Event('verschoben'));
      } else {
        // Nur Zahlen tauschen, damit Knöpfe den Fokus behalten.
        const now = card().querySelectorAll('[data-live]');
        next.querySelectorAll('[data-live]').forEach((el, i) => {
          if (el.localName !== 'progress') now[i].textContent = el.textContent;
          else if (el.hasAttribute('value')) now[i].value = el.value;
        });
      }
      if (card().querySelector('.laeuft, .wartet')) wait = 1000;
    }
  } catch { /* NAS kurz weg, gleich nochmal */ }
  setTimeout(look, wait);
}
look();
