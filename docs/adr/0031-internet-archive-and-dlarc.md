# ADR-0031: Internet Archive provider, starting with DLARC

- Status: Accepted
- Date: 2026-12-12

## Context
The owner, a radio amateur, asked for as much as possible of DLARC, the
Digital Library of Amateur Radio & Communications on the Internet Archive
(archive.org/details/dlarc), and later for license-safe downloads from the
rest of archive.org (2026-12-12).

DLARC held about 253,000 items in about 600 sub-collections in December
2026: magazines, club newsletters, manuals, catalogs, podcasts and video.
There is no license for the library as a whole. Per item:
- about 5,800 carry the Public Domain Mark, most of them US government
  works (the Navy's NEETS course, Army TM 11 manuals, NTIA/ITS reports, FCC
  and NBS documents);
- about 22,400 carry a Creative Commons license, mostly BY-NC-ND;
- the rest state no license. Some collections state rights in their
  description (the CQ collection: "Issues published before 1964 have lost
  their copyright and are in the public domain");
- the lending library (`dlarc-library`) and QST are loan-only or
  copyrighted.

Archive.org publishes an item's files with size, MD5 and SHA-1 (no
SHA-256), and each scanned item carries page images and OCR derivatives
that are 90 % or more of its size: a NEETS module is a 2 MB PDF in a
127 MB item.

## Decision
- **A provider, `ia`** (`internal/catalog/archiveorg.go`), on by default
  (Settings → Catalog sources → Internet Archive). Its first content is
  **reviewed packs**: one resource made of the items a maintainer-reviewed
  search query selects. Packs and rules live in
  `internal/catalog/bundled/archiveorg.json`.
  - Phase 1 packs: NEETS (23 modules), NTIA/ITS reports (about 184), Army
    TM 11 manuals (about 639) and CQ magazine 1945–1963 (about 231 issues).
    NEETS, NTIA/ITS and CQ join the Amateur Radio Operator collection.
- **Catalog refresh runs one search per pack** and estimates the size from
  archive.org's `item_size` times 0.06 (measured: 1.6 %–9 % for DLARC
  scans), marked as an estimate. The first failed search ends the refresh,
  so an offline refresh fails in one request.
- **Files are chosen at download time** (Resolver): the search runs again,
  then each item's `/metadata` gives the one file a person reads ("Text PDF"
  first, then other PDFs, then EPUB), its size and SHA-1. Private files and
  files without a published SHA-1 are skipped. Files are named after the
  item identifier, so names in a pack cannot collide, and keep the item's
  title for the library's list of contents. If any item's metadata cannot
  be read after three attempts, the download waits and retries rather than
  install a partial pack. The resolved resource is validated like any
  catalog entry. The resolver stays registered when the provider is
  turned off, so queued downloads never fetch the placeholder.
- **Never offered:** items archive.org marks access-restricted or dark,
  items not of media type `texts`, `audio` or `image`, and items in lending or
  copyrighted collections (`inlibrary`, `printdisabled`, `lendinglibrary`,
  `internetarchivebooks`, `dlarc-library`, `pub_qst`).
- **Licenses.** A pack's license is its reviewed rule, marked verified.
  `ArchiveLicense` maps an item's own `licenseurl` for later phases:
  Creative Commons and the Public Domain Mark become SPDX-style records
  noted as declared by the uploader and not verified, so Arcana's rule that
  only verified records claim "permitted" holds; NC stays noncommercial.
  Items with no license become `LicenseRef-rights-unknown`, shown as
  "Personal use", with a note not to copy or sell them (the owner chose to
  offer these, 2026-12-12).
- **No derivatives.** `license.noDerivatives` marks CC ND terms. The reader
  then offers no page translation and the integration API refuses
  `/excerpt` (403); the whole text, `/text` and shared links to the
  unchanged page remain, and citations carry the flag.
- **Multi-file documents.** The library lists a pack's documents under its
  entry; each opens in the document view and is indexed for search.
- **Integrity.** SHA-1 is checked on every file and the install records
  "sha1 matched the value published by ia (weak hash)" with the SHA-256
  Arcana computes. Before resolution the download list marks pack
  downloads unverified, as it does for any entry without SHA-256.

## Phases 2–5 (implemented)
- **Series by decade.** A pack with `splitBy: "decade"` becomes one
  resource per decade of its items' dates (`ia.dlarc-73-magazine-1960s`,
  `…-undated`), so a long run of a magazine can be taken in parts. Packs
  with `licenseFrom: "items"` take the license the items declare: the
  common one if they agree, otherwise `LicenseRef-rights-unknown` with the
  no-derivatives and noncommercial terms of any item carried over. Such
  packs are never in collections (a test enforces it). Added: 73 Magazine,
  CQ 1964–2023, Popular Electronics, Radio-Electronics and Radio News by
  decade; Ham Radio & More, This Week in Amateur Radio, QSO Today and
  Foundations of Amateur Radio (audio) by decade; two QSL card
  collections (images). Their collection names were not checked against
  archive.org from the build machine; a query that finds nothing leaves the
  pack out of the catalog.
- **Audio and pictures.** Items of media type `audio` and `image` are
  offered: audio downloads every file of the best MP3 derivative, pictures
  every JPEG (or PNG), at most 200 files an item, each with its own title
  and date. The library opens recordings in a player (playlist, speed,
  resume where you stopped, kept in the browser) and pictures in a gallery
  (thumbnails, keyboard navigation). Both load files from the content
  origin; the CSP allows it for `img-src` as it already did for
  `media-src`.
- **Search and paste a link.** *Discover → Internet Archive* searches
  archive.org (`advancedsearch.php`, 50 a page), limited to DLARC by
  default. By default only items that declare a license are listed; a
  switch adds items with none, labelled "Personal use". Lending, restricted
  and blocked items, and media types Arcana cannot open, are dropped from
  the query and again from the results. Pasting a link or identifier adds
  one item: its metadata is read, checked the same way and validated, its
  identifier is kept in settings (at most 500) and the resource is stored
  in the catalog and the provider's cache, so it survives a restart
  offline. Item resource IDs are `ia.item-<identifier>` in lower case, with
  a short hash when the identifier has capitals.
- **Rights unknown stays personal.** Items whose source states no license
  are never in collections and drive exports refuse them.
- **Browser extension.** A `library:queue` integration scope allows only
  `POST /library/suggest {ref, title}`: the item waits in *Discover →
  Internet Archive* until the operator accepts (adds and downloads) or
  dismisses it (at most 100 waiting). `tools/browser-extension/` is a
  Manifest V3 extension for Chromium browsers and Firefox that adds an
  "Add to Arcana" button on archive.org item pages and pairs through the
  existing pairing flow, asking host permission for the paired Arcana
  only. The cross-site request guard lets a browser extension origin
  (`chrome-extension://`, `moz-extension://`, `safari-web-extension://`)
  reach the integration API, which needs a bearer token anyway, and
  nothing else.
- **Retries.** A 4xx answer from archive.org is not retried; network
  errors and 5xx are, three times.
- Not done: OCR text (`_djvu.txt`) in search, and a signed feed of every
  DLARC sub-collection with measured sizes.

## Consequences
- Arcana contacts archive.org on catalog refresh (one request per pack)
  and when a pack download starts (one search plus one request per item,
  two at a time). The TM 11 pack resolves with about 640 requests.
- An item removed or darkened on archive.org drops out of the next
  download of its pack; copies already installed stay.
- Pack versions are the newest item's publication date, so items added to
  a pack are offered as an update.
