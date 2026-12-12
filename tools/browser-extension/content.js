// Adds an "Add to Arcana" button to archive.org item pages. Pressing it
// sends only the item's identifier and title to the Arcana you paired with,
// where the owner accepts or dismisses the suggestion.
(() => {
  const ext = globalThis.browser || globalThis.chrome;
  const m = location.pathname.match(/^\/details\/([A-Za-z0-9._-]+)/);
  if (!m || document.getElementById('arcana-add')) return;
  const id = m[1];
  const title = (document.querySelector('meta[property="og:title"]')?.content || document.title || id).trim();

  const box = document.createElement('div');
  box.id = 'arcana-add';
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.textContent = 'Add to Arcana';
  const msg = document.createElement('span');
  msg.setAttribute('role', 'status');
  box.append(btn, msg);
  document.body.appendChild(box);

  btn.addEventListener('click', async () => {
    btn.disabled = true;
    msg.textContent = 'Sending…';
    let res;
    try {
      res = await ext.runtime.sendMessage({ type: 'suggest', ref: id, title });
    } catch (e) {
      res = { ok: false, error: 'The extension could not be reached. Reload the page.' };
    }
    msg.textContent = res && res.ok ? res.message : (res && res.error) || 'Something went wrong.';
    box.classList.toggle('ok', !!(res && res.ok));
    box.classList.toggle('err', !(res && res.ok));
    if (res && res.needsSetup) {
      const a = document.createElement('a');
      a.href = '#';
      a.textContent = ' Open settings';
      a.addEventListener('click', (e) => { e.preventDefault(); ext.runtime.sendMessage({ type: 'options' }); });
      msg.appendChild(a);
    }
    btn.disabled = !!(res && res.ok);
  });
})();
