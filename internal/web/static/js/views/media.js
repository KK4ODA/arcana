import { api, contentURL } from '../api.js';
import { h, fill, clear, licenseBadge } from '../util.js';
import { fmtClock } from './watch.js';

// Audio and pictures from Internet Archive packs (ADR-0031): a player for
// radio shows and podcasts, and a gallery for QSL cards and other images.
// Both play files from the content origin. Where each listener stopped is
// kept in this browser only, like the film player.

async function findResource(id) {
  const lib = await api.get('/api/library');
  return lib.resources.find((x) => x.resourceId === id);
}

function parts(r) {
  if (r.parts && r.parts.length) return r.parts;
  const name = (r.openPath || '').split('/').pop();
  return name ? [{ name, title: r.title, date: r.published }] : [];
}

function fileURL(r, name) {
  return contentURL(`/files/${encodeURIComponent(r.resourceId)}/${encodeURIComponent(name)}`);
}

function header(r) {
  return h('header', null, h('a', { class: 'button', href: '#/library' }, '← Library'), h('h2', null, r.title), licenseBadge(r.license));
}

function footer(r) {
  const lic = r.license || {};
  return h('div', { class: 'body' },
    r.description ? h('p', null, r.description) : null,
    h('p', { class: 'small muted' }, [r.publisher, r.sourceUrl ? `source: ${r.sourceUrl.replace(/^https?:\/\//, '')}` : null].filter(Boolean).join(' · ')),
    lic.notes ? h('p', { class: 'small muted' }, lic.notes) : null,
    r.verification ? h('p', { class: 'small muted' }, `Download check: ${r.verification}.`) : null);
}

const POS = (id) => `arcana-listen:${id}`;

function loadPos(id) {
  try { return JSON.parse(localStorage.getItem(POS(id)) || 'null'); } catch (_) { return null; }
}
function savePos(id, name, t) {
  try { localStorage.setItem(POS(id), JSON.stringify({ name, t: Math.floor(t) })); } catch (_) { /* nothing to resume later */ }
}

export async function listenView(main, id, params) {
  const r = await findResource(id);
  if (!r) {
    main.appendChild(h('div', { class: 'banner err' }, 'This recording is not on this drive.'), h('a', { class: 'button', href: '#/library' }, '← Library'));
    return null;
  }
  document.title = `${r.title} — Arcana`;
  const list = parts(r);
  const audio = h('audio', { controls: true, preload: 'metadata', 'aria-label': r.title });
  const now = h('div', { class: 'now-playing' });
  const speed = h('select', { 'aria-label': 'Playback speed' }, [0.75, 1, 1.25, 1.5, 2].map((v) => h('option', { value: v, selected: v === 1 }, `${v}×`)));
  speed.addEventListener('change', () => { audio.playbackRate = Number(speed.value); });
  const resume = h('div', { class: 'row resume', hidden: true });
  const problem = h('div', { class: 'banner err', hidden: true, role: 'alert' });
  const ol = h('ol', { class: 'playlist' });
  let current = -1;

  function play(i, at = 0, start = true) {
    if (i < 0 || i >= list.length) return;
    current = i;
    audio.src = fileURL(r, list[i].name);
    audio.playbackRate = Number(speed.value);
    fill(now, h('b', null, list[i].title || list[i].name), list[i].date ? h('span', { class: 'small muted' }, ` · ${list[i].date}`) : null);
    [...ol.children].forEach((li, k) => li.classList.toggle('current', k === i));
    problem.hidden = true;
    const go = () => { if (at > 0) audio.currentTime = at; if (start) audio.play().catch(() => {}); };
    audio.addEventListener('loadedmetadata', go, { once: true });
  }

  list.forEach((p, i) => ol.appendChild(h('li', null,
    h('a', { href: '#', onclick: (e) => { e.preventDefault(); play(i); } }, p.title || p.name),
    p.date ? h('span', { class: 'small muted' }, ` · ${p.date}`) : null)));

  let lastSaved = 0;
  audio.addEventListener('timeupdate', () => {
    if (current >= 0 && Math.abs(audio.currentTime - lastSaved) >= 5) { lastSaved = audio.currentTime; savePos(id, list[current].name, audio.currentTime); }
  });
  audio.addEventListener('play', () => { resume.hidden = true; });
  audio.addEventListener('ended', () => {
    if (current + 1 < list.length) play(current + 1);
    else savePos(id, '', 0);
  });
  audio.addEventListener('error', () => {
    problem.hidden = false;
    fill(problem, 'This browser cannot play this recording. The file may be missing; run a library check on the computer running Arcana. ',
      current >= 0 ? h('a', { href: fileURL(r, list[current].name), target: '_blank', rel: 'noopener' }, 'Open the file directly') : null);
  });

  const want = params && params.get('part');
  const saved = loadPos(id);
  const startAt = want ? list.findIndex((p) => p.name === want) : -1;
  if (startAt >= 0) {
    play(startAt, 0, false);
  } else if (saved && saved.name) {
    const i = list.findIndex((p) => p.name === saved.name);
    if (i >= 0) {
      play(i, 0, false);
      if (saved.t > 30) {
        fill(resume, h('span', { class: 'small' }, `You stopped in “${list[i].title || list[i].name}” at ${fmtClock(saved.t)}.`),
          h('button', { class: 'primary', onclick: () => { resume.hidden = true; audio.currentTime = saved.t; audio.play().catch(() => {}); } }, `Continue from ${fmtClock(saved.t)}`));
        resume.hidden = false;
      }
    } else play(0, 0, false);
  } else if (list.length) play(0, 0, false);

  main.appendChild(h('section', { class: 'panel watch listen' },
    header(r),
    (r.warnings || []).map((w) => h('div', { class: 'notice' }, w.text)),
    h('div', { class: 'audio-bar' }, now, h('div', { class: 'row' }, audio, speed)),
    resume, problem,
    list.length > 1 ? h('div', { class: 'body' }, h('h3', null, `${list.length} recordings`), ol) : null,
    footer(r)));
  return () => {
    if (current >= 0) savePos(id, audio.ended ? '' : list[current].name, audio.ended ? 0 : audio.currentTime);
    audio.pause(); audio.removeAttribute('src'); audio.load();
  };
}

export async function galleryView(main, id, params) {
  const r = await findResource(id);
  if (!r) {
    main.appendChild(h('div', { class: 'banner err' }, 'These pictures are not on this drive.'), h('a', { class: 'button', href: '#/library' }, '← Library'));
    return null;
  }
  document.title = `${r.title} — Arcana`;
  const list = parts(r);
  const big = h('div', { class: 'gallery-view', hidden: true });
  let shown = -1;
  function show(i) {
    if (i < 0 || i >= list.length) return;
    shown = i;
    const p = list[i];
    fill(big,
      h('div', { class: 'row' },
        h('button', { onclick: () => show(i - 1), disabled: i === 0 }, '← Previous'),
        h('span', { class: 'grow small' }, `${i + 1} of ${list.length}: `, h('b', null, p.title || p.name), p.date ? ` · ${p.date}` : ''),
        h('a', { class: 'button', href: fileURL(r, p.name), target: '_blank', rel: 'noopener' }, 'Full size'),
        h('button', { onclick: () => show(i + 1), disabled: i === list.length - 1 }, 'Next →'),
        h('button', { onclick: close }, 'Close')),
      h('img', { src: fileURL(r, p.name), alt: p.title || p.name }));
    big.hidden = false;
    big.scrollIntoView({ block: 'start' });
  }
  function close() { big.hidden = true; clear(big); shown = -1; }
  const onKey = (e) => {
    if (shown < 0) return;
    if (e.key === 'ArrowLeft') show(shown - 1);
    else if (e.key === 'ArrowRight') show(shown + 1);
    else if (e.key === 'Escape') close();
  };
  window.addEventListener('keydown', onKey);
  const grid = h('ul', { class: 'gallery' }, list.map((p, i) => h('li', null,
    h('button', { class: 'thumb', onclick: () => show(i), title: p.title || p.name },
      h('img', { src: fileURL(r, p.name), alt: p.title || p.name, loading: 'lazy' }),
      h('span', { class: 'small' }, p.title || p.name)))));
  main.appendChild(h('section', { class: 'panel watch gallery-panel' },
    header(r),
    (r.warnings || []).map((w) => h('div', { class: 'notice' }, w.text)),
    big,
    h('div', { class: 'body' }, h('p', { class: 'small muted' }, `${list.length} pictures`), grid),
    footer(r)));
  const want = params && params.get('part');
  if (want) show(list.findIndex((p) => p.name === want));
  return () => window.removeEventListener('keydown', onKey);
}
