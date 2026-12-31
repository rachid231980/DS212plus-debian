// Zeigt ungespeicherte Änderungen an und warnt, bevor sie verloren gehen.
const forms = [...document.querySelectorAll('form.rights')];
const changed = (form) => [...form.elements].some((e) => 'checked' in e && e.checked !== e.defaultChecked);
let sending = null;
for (const form of forms) {
  form.reset(); // der Browser stellt sonst alte Auswahl wieder her
  form.addEventListener('change', () => { form.querySelector('.unsaved').hidden = !changed(form); });
  form.addEventListener('submit', () => { sending = form; });
}
addEventListener('beforeunload', (e) => {
  if (forms.some((form) => form !== sending && changed(form))) e.preventDefault();
  sending = null;
});

// Nach dem Speichern oder Anlegen die betroffene Person aufgeklappt zeigen.
const person = location.hash && document.getElementById(decodeURIComponent(location.hash.slice(1)));
if (person) {
  person.open = true;
  person.scrollIntoView();
}
