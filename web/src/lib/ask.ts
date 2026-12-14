import { esc } from './format';

// askPassword shows a masked input in a modal; resolves null on cancel.
export function askPassword(label: string, minLength = 0): Promise<string | null> {
  const dlg = document.createElement('dialog');
  dlg.innerHTML = `<form method="dialog" class="stack">
    <label for="askpw">${esc(label)}</label>
    <input id="askpw" type="password" autocomplete="new-password" ${minLength ? `minlength="${minLength}" required` : ''} />
    <div class="row"><button class="primary" value="ok">OK</button><button value="cancel" formnovalidate>Cancel</button></div></form>`;
  document.body.append(dlg);
  dlg.showModal();
  return new Promise((resolve) => {
    dlg.addEventListener('close', () => {
      const v = (dlg.querySelector('input') as HTMLInputElement).value;
      resolve(dlg.returnValue === 'ok' ? v : null);
      dlg.remove();
    });
  });
}
