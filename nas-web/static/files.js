const $ = (id) => document.getElementById(id);

// ── DIALOGE ──
$('new-folder').onclick = () => $('folder-dialog').showModal();
document.querySelectorAll('[data-close]').forEach((b) => { b.onclick = () => b.closest('dialog').close(); });
document.querySelectorAll('dialog').forEach((d) => {
  d.onclick = (e) => { if (e.target === d) d.close(); };
});

// ── MENÜ „…“: kurze Liste am Knopf, am Handy unten. Seltenes öffnet sich im selben Fenster. ──
const edit = $('edit-dialog');
let from = null;
function place() {
  const phone = matchMedia('(max-width:760px)').matches;
  const { right, bottom } = from.getBoundingClientRect();
  edit.style.left = phone ? '' : `${Math.max(16, Math.min(right - edit.offsetWidth, innerWidth - edit.offsetWidth - 16))}px`;
  edit.style.top = phone ? '' : `${Math.max(16, Math.min(bottom + 4, innerHeight - edit.offsetHeight - 16))}px`;
}
function view(name) {
  edit.querySelectorAll('[data-view]').forEach((v) => { v.hidden = v.dataset.view !== name; });
  place();
  if (name === 'start') return;
  const field = edit.querySelector(`[data-view=${name}] :is([name=name], :checked, button)`);
  field.focus();
  if (field.name === 'name') { // Endung stehen lassen, wie im Explorer
    const dot = from.dataset.folder === undefined ? field.value.lastIndexOf('.') : -1;
    field.setSelectionRange(0, dot > 0 ? dot : field.value.length);
  }
}
addEventListener('resize', () => { if (edit.open) place(); });
document.addEventListener('click', (event) => {
  const open = event.target.closest('[data-open]');
  if (open) { view(open.dataset.open); return; }
  const button = event.target.closest('.more[data-path]');
  if (!button) return;
  from = button;
  const { path, name, symbol, farbe, tv: seen } = button.dataset;
  const folder = 'folder' in button.dataset;
  const usb = 'usb' in button.dataset;
  const locked = 'locked' in button.dataset;
  $('ed').textContent = name;
  $('get').href = (folder ? '/zip?pfad=' : '/download?pfad=') + encodeURIComponent(path);
  $('get').querySelector('span').textContent = folder ? 'Als ZIP herunterladen' : 'Herunterladen';
  edit.querySelectorAll('[name=pfad]').forEach((input) => { input.value = path; });
  edit.querySelectorAll('[name=name]').forEach((input) => { input.value = name; });
  const item = (key) => edit.querySelector(`[data-open=${key}]`);
  item('name').hidden = $('move-one').hidden = $('remove').hidden = locked || usb;
  item('look').hidden = item('tv').hidden = !folder; // beides geht auch bei freigegebenen Ordnern
  $('locked').hidden = !locked || usb;
  $('eject').hidden = !usb;
  $('move-one').onclick = () => { edit.close(); openMove([path]); };
  $('look').elements.symbol.value = symbol ?? '';
  $('look').elements.farbe.value = farbe ?? '';
  const tv = $('tv');
  tv.elements.an.value = seen === 'an' ? 'nein' : 'ja';
  item('tv').querySelector('small').textContent = seen ? 'an' : 'aus';
  tv.querySelector('.buttons button').hidden = seen === 'darin';
  tv.querySelector('.buttons button').textContent = seen === 'an' ? 'Nicht mehr zeigen' : 'Am Fernseher zeigen';
  tv.querySelector('p').textContent = {
    an: 'Alle im Heimnetz können die Bilder und Videos darin ohne Passwort ansehen.',
    darin: 'Am Fernseher zu sehen, weil ein Ordner darüber eingeschaltet ist.',
  }[seen] ?? 'Bilder und Videos darin sind dann für alle im Heimnetz ohne Passwort sichtbar.';
  edit.showModal();
  view('start');
});

// ── LISTE: beim Scrollen nachladen ──
const list = document.querySelector('.list');
const bottom = () => document.querySelector('.pages a[rel=next]');
let loading = null;
const loadMore = () => loading ??= (async () => {
  try {
    const answer = await fetch(bottom().href);
    if (!answer.ok || answer.redirected) return false; // abgemeldet: Der Link bleibt stehen
    const page = new DOMParser().parseFromString(await answer.text(), 'text/html');
    list.append(...page.querySelectorAll('.list > li'));
    const next = page.querySelector('.pages a[rel=next]');
    if (next) bottom().href = next.href; else bottom().remove();
    return true;
  } catch { return false; } finally { loading = null; }
})();
if (bottom()) {
  const watcher = new IntersectionObserver(async ([seen]) => {
    if (!seen.isIntersecting) return;
    watcher.disconnect();
    if (await loadMore() && bottom()) watcher.observe(bottom()); // meldet sich gleich wieder, falls noch sichtbar
  }, { rootMargin: '1200px' });
  watcher.observe(bottom());
}

// ── STELLE MERKEN: nach Löschen, Umbenennen und „Zurück“ geht es dort weiter ──
const query = new URLSearchParams(location.search);
const spot = 'stelle ' + (query.get('pfad') ?? '.') + (query.get('suche') ?? '');
addEventListener('pagehide', () => sessionStorage.setItem(spot, JSON.stringify([list?.children.length ?? 0, scrollY])));
const fresh = sessionStorage.getItem('neu geladen');
sessionStorage.removeItem('neu geladen');
if (fresh || query.has('ok') || query.has('fehler') || performance.getEntriesByType('navigation')[0]?.type === 'back_forward') {
  const [count, y] = JSON.parse(sessionStorage.getItem(spot) ?? '[0,0]');
  (async () => {
    while (list && bottom() && list.children.length < count - 1 && await loadMore());
    if (y < 200) return;
    scrollTo(0, y);
    document.querySelectorAll('.note:not(a)').forEach((note) => {
      note.classList.add('float');
      setTimeout(() => note.classList.remove('float'), 12000);
    });
  })();
}

// Nach dem Verschieben im Hintergrund stimmt die Liste nicht mehr.
document.addEventListener('verschoben', () => {
  if (selecting || running || document.querySelector('dialog[open], :popover-open')) return;
  const to = new URL(location);
  ['ok', 'fehler', 'siegel', 'rueckgaengig', 'zurueck'].forEach((name) => to.searchParams.delete(name));
  sessionStorage.setItem('neu geladen', 'ja');
  location.replace(to);
});

// ── AUSWÄHLEN: Strg und Umschalt gehen wie im Explorer ──
const bulk = $('bulk');
const boxes = () => [...list.querySelectorAll('.tick input')];
const chosen = () => boxes().filter((b) => b.checked).map((b) => b.value);
let selecting = false;
let shift = false;
let last = null;
function count() {
  const n = chosen().length;
  bulk.querySelector('[role=status]').textContent = `${n.toLocaleString('de-DE')} ausgewählt`;
  bulk.querySelectorAll('.act').forEach((b) => { b.disabled = !n; });
  $('all').textContent = n && n === boxes().length && !bottom() ? 'Keine auswählen' : 'Alle auswählen';
}
function select(on) {
  selecting = on;
  document.body.classList.toggle('selecting', on);
  $('select').setAttribute('aria-pressed', on);
  bulk.hidden = !on;
  if (!on) boxes().forEach((b) => { b.checked = false; });
  count();
}
if (list) {
  $('select').onclick = () => select(!selecting);
  $('end').onclick = () => select(false);
  $('all').onclick = async () => {
    const on = chosen().length < boxes().length || !!bottom();
    const text = bulk.querySelector('[role=status]');
    while (on && bottom() && await loadMore()) text.textContent = `${list.children.length.toLocaleString('de-DE')} geladen …`;
    boxes().forEach((b) => { b.checked = on; });
    count();
    if (on && bottom()) text.textContent += ', der Rest ließ sich nicht laden';
  };
  list.addEventListener('click', (e) => {
    if (e.target.closest('.more, .get')) return;
    const mark = e.target.closest('li')?.querySelector('.tick input');
    if (mark) shift ||= e.shiftKey;
    if (!e.target.closest('a') || !(selecting || e.shiftKey || e.ctrlKey || e.metaKey)) return;
    e.preventDefault();
    mark?.click();
  });
  list.addEventListener('change', (e) => {
    const all = boxes();
    const [from, to] = [all.indexOf(e.target), all.indexOf(last)].sort((x, y) => x - y);
    if (shift && from >= 0) all.slice(from, to + 1).forEach((b) => { b.checked = e.target.checked; });
    shift = false;
    last = e.target;
    if (selecting) count(); else select(true);
  });
  addEventListener('keydown', (e) => {
    if (!selecting || document.querySelector('dialog[open]')) return;
    if (e.key === 'Escape') select(false);
    if (e.key === 'a' && (e.ctrlKey || e.metaKey) && e.target.type !== 'search') { e.preventDefault(); $('all').click(); }
  });
  $('move-many').onclick = () => openMove(chosen());
  $('get-many').onclick = () => {
    const values = [...chosen().map((path) => ['pfad', path]), ['von', bulk.elements.von.value]];
    const address = '/zip?' + new URLSearchParams(values);
    if (address.length < 8000) { location.href = address; return; }
    const form = document.createElement('form'); // sehr viele Dateien passen nicht in die Adresse
    form.method = 'post';
    form.action = '/zip';
    for (const [name, value] of values) form.append(Object.assign(document.createElement('input'), { type: 'hidden', name, value }));
    document.body.append(form);
    form.submit();
    form.remove();
  };
  bulk.onsubmit = () => {
    bulk.querySelector('[role=status]').textContent = 'Wird gelöscht …';
    setTimeout(() => bulk.querySelectorAll('button').forEach((b) => { b.disabled = true; })); // nicht zweimal abschicken
  };
}

// ── VERSCHIEBEN: Ordner wählen ──
const move = $('move');
const above = (path) => (path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '.');
let paths = [];
function goLabel() {
  const { path, name } = $('pick').dataset;
  const into = move.elements.neu.value.trim();
  const already = !into && paths.every((p) => above(p) === path);
  $('go').disabled = already || !name;
  $('go').textContent = already ? 'Wähle einen anderen Ordner' : `Nach „${into || name}“ verschieben`;
}
async function browse(path) {
  $('go').disabled = true;
  try {
    const answer = await fetch('/ordner?pfad=' + encodeURIComponent(path));
    const next = new DOMParser().parseFromString(await answer.text(), 'text/html').getElementById('pick');
    if (!next) return location.reload(); // Anmeldung abgelaufen
    $('pick').replaceWith(next);
    next.querySelectorAll('[data-go]').forEach((b) => { b.disabled = paths.includes(b.dataset.go); });
    next.querySelector('strong').focus();
    move.elements.ziel.value = next.dataset.path;
    goLabel();
  } catch { $('pick').textContent = 'Keine Verbindung zum NAS. Schließe das Fenster und versuche es noch einmal.'; }
}
function openMove(items) {
  paths = items;
  move.reset();
  $('mt').textContent = (items.length === 1 ? `„${items[0].slice(items[0].lastIndexOf('/') + 1)}“` : `${items.length.toLocaleString('de-DE')} Einträge`) + ' verschieben';
  $('move-dialog').showModal();
  browse(query.get('pfad') || '.');
}
$('move-dialog').addEventListener('click', (e) => {
  const go = e.target.closest('[data-go]');
  if (go) browse(go.dataset.go);
});
move.elements.neu.oninput = goLabel;
move.addEventListener('formdata', (e) => paths.forEach((p) => e.formData.append('pfad', p)));
move.onsubmit = () => {
  $('go').textContent = 'Wird verschoben …';
  setTimeout(() => { $('go').disabled = true; });
};

// ── SUCHE: das Kreuz im Feld beendet sie ──
const find = document.querySelector('#find [type=search]');
find.addEventListener('search', () => { if (!find.value && query.get('suche')) find.form.submit(); });
find.form.onsubmit = (e) => { if (!find.value.trim() && !query.get('suche')) e.preventDefault(); };

// ── HOCHLADEN ──
const box = $('progress');
const input = document.querySelector('#upload input');
let running = false;

function send(files) {
  if (!files.length || running) return;
  const data = new FormData();
  for (const file of files) data.append('datei', file);
  const bar = box.querySelector('progress');
  const text = box.querySelector('p');
  const what = files.length === 1 ? files[0].name : `${files.length} Dateien`;
  const request = new XMLHttpRequest();
  request.open('POST', $('upload').action);
  request.upload.onprogress = (e) => {
    const percent = e.total ? Math.floor(e.loaded / e.total * 100) : 0;
    bar.value = percent;
    text.textContent = percent < 100 ? `${what}: ${percent} %` : `${what}: wird gespeichert …`;
  };
  request.onload = () => { running = false; location.href = request.responseURL; };
  request.onerror = () => {
    running = false;
    input.value = '';
    text.textContent = 'Verbindung abgebrochen. Wähle die Dateien noch einmal aus. Schon Gespeichertes wird nicht überschrieben.';
  };
  running = true;
  box.hidden = false;
  text.textContent = `${what} wird übertragen …`;
  request.send(data);
}
input.onchange = () => send([...input.files]);
addEventListener('beforeunload', (e) => { if (running) e.preventDefault(); });

// ── DATEIEN AUF DIE SEITE ZIEHEN ──
addEventListener('dragover', (e) => {
  if (!e.dataTransfer.types.includes('Files')) return;
  e.preventDefault();
  document.body.classList.add('drop');
});
addEventListener('dragleave', (e) => { if (!e.relatedTarget) document.body.classList.remove('drop'); });
addEventListener('drop', (e) => {
  if (!e.dataTransfer.types.includes('Files')) return;
  e.preventDefault();
  document.body.classList.remove('drop');
  send([...e.dataTransfer.files]);
});
