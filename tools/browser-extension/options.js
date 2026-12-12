// Pairs the extension with an Arcana, asking for the library:queue scope
// only: it can suggest archive.org items and do nothing else.
const ext = globalThis.browser || globalThis.chrome;
const API = '/api/integration/v1';
const $ = (id) => document.getElementById(id);
const status = $('status');

function say(text, cls) {
  status.className = cls || '';
  status.textContent = text;
}

async function show() {
  const s = await ext.storage.local.get(['server', 'token']);
  if (s.server) $('server').value = s.server;
  say(s.token ? `Paired with ${s.server}.` : 'Not paired yet.');
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

$('pair').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  let url;
  try {
    url = new URL($('server').value.trim());
    if (!/^https?:$/.test(url.protocol)) throw new Error();
  } catch (_) {
    say('Enter an address that starts with http:// or https://.', 'err');
    return;
  }
  const server = url.origin;
  // Permission to reach only this Arcana; asked when pairing.
  const granted = await ext.permissions.request({ origins: [`${server}/*`] });
  if (!granted) { say('The browser did not allow the extension to reach that address.', 'err'); return; }
  let p;
  try {
    const r = await fetch(`${server}${API}/pair`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: 'Add to Arcana (browser extension)', scopes: ['library:queue'] }),
    });
    p = await r.json();
    if (!r.ok) throw new Error(p.error || `Arcana answered ${r.status}.`);
  } catch (e) {
    say(`Cannot pair: ${e.message}`, 'err');
    return;
  }
  status.className = '';
  status.replaceChildren('Approve the request in Arcana under Settings → Integrations. It shows the code ',
    Object.assign(document.createElement('span'), { className: 'code', textContent: p.code }), '.');
  const until = Date.now() + 10 * 60 * 1000;
  while (Date.now() < until) {
    await sleep(2000);
    let d;
    try {
      const r = await fetch(`${server}${API}/pair/${encodeURIComponent(p.id)}?secret=${encodeURIComponent(p.secret)}`);
      d = await r.json();
    } catch (_) { continue; }
    if (d.status === 'approved' && d.token) {
      await ext.storage.local.set({ server, token: d.token });
      say(`Paired with ${server}. Open an item on archive.org and press Add to Arcana.`);
      return;
    }
    if (d.status === 'denied' || d.status === 'unknown') {
      say(d.status === 'denied' ? 'Arcana declined the request.' : 'The request expired. Pair again.', 'err');
      return;
    }
  }
  say('The request expired. Pair again.', 'err');
});

$('forget').addEventListener('click', async () => {
  await ext.storage.local.remove(['server', 'token']);
  say('Forgotten. Revoke the token in Arcana under Settings → Integrations too.');
});

show();
