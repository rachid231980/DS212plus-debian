// Zählt mit, was angekreuzt ist. Ohne JavaScript geht die Auswahl trotzdem.
const form = document.getElementById('choose');
if (form) {
  const boxes = [...form.querySelectorAll('.tick input')];
  const all = document.getElementById('all');
  const go = form.querySelector('.act');
  const count = () => {
    const n = boxes.filter((b) => b.checked).length;
    form.querySelector('[role=status]').textContent = n ? `${n.toLocaleString('de-DE')} ausgewählt` : 'Nichts ausgewählt';
    go.disabled = !n;
    all.textContent = n === boxes.length ? 'Keine auswählen' : 'Alle auswählen';
  };
  all.hidden = false;
  all.onclick = () => {
    const on = boxes.some((b) => !b.checked);
    boxes.forEach((b) => { b.checked = on; });
    count();
  };
  form.onchange = count;
  // Bei Dateien zählt ein Tipp auf die ganze Zeile.
  form.querySelectorAll('span.item').forEach((el) => {
    el.onclick = () => { el.parentElement.querySelector('input').click(); };
  });
  count();
}
