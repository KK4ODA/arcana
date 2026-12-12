// Add to Arcana: the background script makes every call to Arcana, so the
// token never reaches archive.org pages. It holds no other state.
const ext = globalThis.browser || globalThis.chrome;
const API = '/api/integration/v1';

async function settings() {
  const s = await ext.storage.local.get(['server', 'token']);
  return { server: (s.server || '').replace(/\/+$/, ''), token: s.token || '' };
}

async function suggest(ref, title) {
  const { server, token } = await settings();
  if (!server || !token) return { ok: false, error: 'Pair with Arcana first (open the extension’s options).', needsSetup: true };
  let r;
  try {
    r = await fetch(`${server}${API}/library/suggest`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
      body: JSON.stringify({ ref, title }),
    });
  } catch (e) {
    return { ok: false, error: `Cannot reach Arcana at ${server}.` };
  }
  const d = await r.json().catch(() => ({}));
  if (r.status === 401 || r.status === 403) return { ok: false, error: d.error || 'Arcana refused the token. Pair again.', needsSetup: true };
  if (!r.ok) return { ok: false, error: d.error || `Arcana answered ${r.status}.` };
  return { ok: true, message: d.message || 'Suggested.' };
}

ext.runtime.onMessage.addListener((msg, _sender, reply) => {
  if (msg && msg.type === 'suggest') {
    suggest(String(msg.ref || ''), String(msg.title || '')).then(reply);
    return true; // answer asynchronously
  }
  if (msg && msg.type === 'options') {
    ext.runtime.openOptionsPage();
  }
  return false;
});

ext.action.onClicked.addListener(() => ext.runtime.openOptionsPage());
