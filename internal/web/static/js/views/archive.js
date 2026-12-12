import { api, getSession } from '../api.js';
import { h, fill, clear, fmtBytes, licenseBadge, toast } from '../util.js';

// Discover → Internet Archive (ADR-0031): search archive.org, or paste a
// link, and add an item to the library. Lending and restricted items never
// appear. Items that state no license are hidden unless asked for and are
// labelled "Personal use". Programs paired with "library:queue" (the
// browser extension) can suggest items; they wait here for the operator.

const MEDIA = [['', 'Texts, audio and images'], ['texts', 'Texts'], ['audio', 'Audio'], ['image', 'Images']];

export async function archiveView(main, params) {
  const s = getSession();
  const canChange = s.admin && !s.readOnly;
  document.title = 'Internet Archive — Arcana';
  const q = h('input', { type: 'search', placeholder: 'Search the Internet Archive (for example: antenna handbook)', 'aria-label': 'Search the Internet Archive', value: params.get('q') || '' });
  const media = h('select', { 'aria-label': 'Kind of item' }, MEDIA.map(([v, l]) => h('option', { value: v }, l)));
  const dlarc = h('input', { type: 'checkbox', checked: params.get('dlarc') !== '0' });
  const unlicensed = h('input', { type: 'checkbox' });
  const results = h('div', { 'aria-live': 'polite' });
  const more = h('div', { class: 'row' });
  const suggestions = h('div');
  const link = h('input', { type: 'url', placeholder: 'archive.org/details/… link or identifier', 'aria-label': 'Internet Archive link or identifier' });
  let page = 1;

  async function add(ref, download, btn) {
    if (btn) btn.disabled = true;
    try {
      const res = await api.post('/api/archive/items', { ref, download });
      toast(download ? `${res.resource.title}: ${res.status === 'queued' ? 'download queued' : res.status}.` : `${res.resource.title} is in the catalog.`);
      return res;
    } catch (e) {
      toast(e.message);
      if (btn) btn.disabled = false;
      return null;
    }
  }

  function hitRow(x) {
    const kind = { texts: 'Text', audio: 'Audio', image: 'Images' }[x.mediaType] || x.mediaType;
    const status = x.status === 'installed' ? h('span', { class: 'badge ok' }, 'Installed') : x.status === 'added' ? h('span', { class: 'badge info' }, 'In catalog') : null;
    const dl = h('button', { class: 'primary', disabled: !canChange || x.status === 'installed' }, 'Download');
    dl.addEventListener('click', async () => { if (await add(x.identifier, true, dl)) dl.textContent = 'Queued'; });
    return h('li', { class: 'row' },
      h('div', { class: 'grow' },
        h('b', null, x.title), ' ', licenseBadge(x.license), ' ', status,
        x.inDlarc ? h('span', { class: 'badge info', title: 'Digital Library of Amateur Radio & Communications' }, 'DLARC') : null,
        h('div', { class: 'small muted' }, [kind, x.creator, x.date, x.sizeEstimate ? `about ${fmtBytes(x.sizeEstimate)}` : null].filter(Boolean).join(' · '),
          ' · ', h('a', { href: x.sourceUrl, target: '_blank', rel: 'noopener noreferrer' }, 'archive.org page'))),
      canChange ? dl : null);
  }

  async function search(next) {
    page = next ? page + 1 : 1;
    if (!next) fill(results, h('p', { class: 'small muted' }, 'Searching the Internet Archive…'));
    clear(more);
    const qs = new URLSearchParams({ q: q.value.trim(), media: media.value, page: String(page) });
    if (dlarc.checked) qs.set('collection', 'dlarc');
    if (unlicensed.checked) qs.set('unlicensed', '1');
    try {
      const res = await api.get(`/api/archive/search?${qs}`);
      if (!next) clear(results);
      if (!res.results.length && page === 1) {
        results.appendChild(h('p', { class: 'empty' }, unlicensed.checked ? 'Nothing found.' : 'Nothing with a stated license found. Tick “Include items with no license” to see more.'));
        return;
      }
      let ul = results.querySelector('ul.results');
      if (!ul) { ul = h('ul', { class: 'results' }); results.append(h('p', { class: 'small muted' }, `${res.total} matches on archive.org.`), ul); }
      res.results.forEach((x) => ul.appendChild(hitRow(x)));
      if (page * 50 < res.total && page < 50) more.appendChild(h('button', { onclick: () => search(true) }, 'More results'));
    } catch (e) {
      fill(results, h('div', { class: 'banner err' }, e.message));
    }
  }

  async function loadSuggestions() {
    if (!canChange) return;
    try {
      const { suggestions: list } = await api.get('/api/archive/suggestions');
      if (!list.length) { clear(suggestions); return; }
      fill(suggestions, h('section', { class: 'panel' },
        h('header', null, h('h2', null, `Suggested from a browser (${list.length})`)),
        h('ul', { class: 'results' }, list.map((sg) => {
          const accept = h('button', { class: 'primary' }, 'Add and download');
          const dismiss = h('button', null, 'Dismiss');
          const decide = async (d) => {
            accept.disabled = dismiss.disabled = true;
            try {
              const r = await api.post(`/api/archive/suggestions/${encodeURIComponent(sg.id)}/${d}`, {});
              toast(d === 'accept' ? `Added: ${r.status}.` : 'Dismissed.');
            } catch (e) { toast(e.message); }
            loadSuggestions();
          };
          accept.addEventListener('click', () => decide('accept'));
          dismiss.addEventListener('click', () => decide('dismiss'));
          return h('li', { class: 'row' },
            h('div', { class: 'grow' }, h('b', null, sg.title || sg.identifier),
              h('div', { class: 'small muted' }, `${sg.identifier} · from ${sg.from || 'a paired program'} · `,
                h('a', { href: sg.sourceUrl, target: '_blank', rel: 'noopener noreferrer' }, 'archive.org page'))),
            accept, dismiss);
        }))));
    } catch (_) { clear(suggestions); }
  }

  const pasteBtn = h('button', { disabled: !canChange }, 'Add and download');
  pasteBtn.addEventListener('click', async () => {
    const v = link.value.trim();
    if (!v) { toast('Paste an archive.org link first.'); return; }
    if (await add(v, true, pasteBtn)) { link.value = ''; pasteBtn.disabled = false; }
  });

  main.appendChild(h('section', { class: 'panel' },
    h('header', null, h('a', { class: 'button', href: '#/discover' }, '← Discover'), h('h2', null, 'Internet Archive')),
    h('div', { class: 'body' },
      h('p', { class: 'small muted' }, 'Add books, magazines, recordings and pictures from archive.org. Arcana downloads what you read, hear or look at (not the page scans), checks each file against the archive’s SHA-1, and records the item’s license. Items the archive only lends are not offered.'),
      h('form', { class: 'row wrap', onsubmit: (e) => { e.preventDefault(); search(false); } },
        q, media, h('button', { class: 'primary', type: 'submit' }, 'Search')),
      h('div', { class: 'row wrap small' },
        h('label', { class: 'inline' }, dlarc, 'Only the amateur radio library (DLARC)'),
        h('label', { class: 'inline', title: 'Items whose uploader stated no license. They are offered for personal reference only.' }, unlicensed, 'Include items with no license (personal use)')),
      h('div', { class: 'row wrap' }, link, pasteBtn),
      canChange ? null : h('p', { class: 'small muted' }, 'Adding items is available on the computer running Arcana or to a signed-in administrator.'))),
  suggestions,
  h('section', { class: 'panel' }, h('div', { class: 'body' }, results, more)));
  loadSuggestions();
  if (q.value.trim()) search(false);
  return null;
}
