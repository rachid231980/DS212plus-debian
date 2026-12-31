// Kopiert die Vorlage. Klappt das nicht, wird der Text markiert.
document.getElementById('copy').onclick = async () => {
  const text = document.getElementById('config');
  const done = document.getElementById('copied');
  try {
    await navigator.clipboard.writeText(text.textContent);
    done.textContent = 'Kopiert';
  } catch {
    getSelection().selectAllChildren(text);
    done.textContent = 'Der Text ist markiert. Kopiere ihn jetzt selbst.';
  }
};
