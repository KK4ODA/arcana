package catalog

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KK4ODA/arcana/internal/fsutil"
)

// ArchiveOrgProvider offers material from the Internet Archive (archive.org),
// starting with reviewed packs from DLARC, the Digital Library of Amateur
// Radio & Communications (ADR-0031).
//
// A pack is one resource made of many archive.org items, chosen by a search
// query that a maintainer reviewed. Catalog refresh runs one search per pack
// and estimates its size; the files, their exact sizes and SHA-1 hashes are
// read from each item's metadata when the user starts the download, so the
// pack always reflects what archive.org currently serves.
//
// Licenses come from the pack's reviewed rule, never from the uploader's
// declaration alone. Items that archive.org lends rather than serves
// (access-restricted, dark, or in a lending collection) are never included.
type ArchiveOrgProvider struct {
	// BaseURL is the archive host, normally "https://archive.org". Tests
	// point it at a local server.
	BaseURL string
	// Concurrency bounds simultaneous metadata requests (default 2).
	Concurrency int
	// Now is injectable for tests.
	Now func() time.Time
	// Sleep is injectable for tests (retry backoff).
	Sleep func(time.Duration)

	rulesOnce sync.Once
	rules     archiveRules
	rulesErr  error
}

// ID implements Provider.
func (p *ArchiveOrgProvider) ID() string { return "ia" }

// Name implements Provider.
func (p *ArchiveOrgProvider) Name() string { return "Internet Archive" }

//go:embed bundled/archiveorg.json
var bundledArchiveOrg []byte

// archiveRules is the reviewed configuration in bundled/archiveorg.json.
type archiveRules struct {
	// BlockedCollections are lending or copyrighted collections whose items
	// are never offered, even if some files are downloadable.
	BlockedCollections []string      `json:"blockedCollections"`
	Packs              []archivePack `json:"packs"`
}

// archivePack is a reviewed set of archive.org items offered as one
// resource.
type archivePack struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	Subcategory string    `json:"subcategory"`
	Tags        []string  `json:"tags"`
	Publisher   string    `json:"publisher"`
	SourceURL   string    `json:"sourceUrl"`
	Languages   []string  `json:"languages"`
	Query       string    `json:"query"`
	MaxItems    int       `json:"maxItems"`
	License     License   `json:"license"`
	Warnings    []Warning `json:"warnings"`
}

// archiveSizeFactor estimates the size of an item's PDF from archive.org's
// item_size, which also counts page images and OCR derivatives. Measured on
// DLARC items in December 2026: NEETS module 1 is 1.6 % PDF, a 1945 CQ issue
// 5 %, a 1964 73 Magazine issue 9 %.
const archiveSizeFactor = 0.06

// archiveMaxPackItems caps a pack so one query cannot turn into thousands of
// metadata requests.
const archiveMaxPackItems = 1000

func (p *ArchiveOrgProvider) base() string {
	if p.BaseURL == "" {
		return "https://archive.org"
	}
	return strings.TrimRight(p.BaseURL, "/")
}

func (p *ArchiveOrgProvider) loadRules() (archiveRules, error) {
	p.rulesOnce.Do(func() {
		p.rulesErr = json.Unmarshal(bundledArchiveOrg, &p.rules)
	})
	return p.rules, p.rulesErr
}

// Fetch implements Provider: one search per reviewed pack.
func (p *ArchiveOrgProvider) Fetch(ctx context.Context, f Fetcher) ([]Resource, error) {
	if !isHTTPURL(p.base()) {
		return nil, errors.New("internet archive: invalid base URL")
	}
	rules, err := p.loadRules()
	if err != nil {
		return nil, fmt.Errorf("internet archive rules: %w", err)
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	verified := now().UTC().Truncate(time.Second)
	var out []Resource
	var errs []error
	for _, pk := range rules.Packs {
		// One attempt per pack: a refresh while offline should fail fast,
		// not wait out retries for every pack.
		docs, err := p.search(ctx, f, pk, 1)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", pk.ID, err))
			if len(out) == 0 {
				// The archive is unreachable; the other packs would fail too.
				break
			}
			continue
		}
		docs = rules.usable(docs)
		if len(docs) == 0 {
			continue
		}
		r := p.packResource(pk, docs)
		r.LastVerified = &verified
		out = append(out, r)
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("internet archive: %w", errors.Join(errs...))
	}
	return out, nil
}

// packResource describes a pack from search results. Its single placeholder
// file is replaced by the real files at download time (Resolve).
func (p *ArchiveOrgProvider) packResource(pk archivePack, docs []archiveDoc) Resource {
	var est int64
	latest, first, last := "", "", ""
	for _, d := range docs {
		est += int64(float64(d.ItemSize) * archiveSizeFactor)
		if d.PublicDate > latest {
			latest = d.PublicDate
		}
		if d.Date != "" && (first == "" || d.Date < first) {
			first = d.Date
		}
		if d.Date > last {
			last = d.Date
		}
	}
	version := archiveDate(latest)
	if version == "" {
		version = "1"
	}
	desc := pk.Description
	desc += fmt.Sprintf(" %d items from the Internet Archive.", len(docs))
	langs := append([]string(nil), pk.Languages...)
	if len(langs) == 0 {
		langs = []string{"en"}
	}
	return Resource{
		ID: "ia." + pk.ID, Provider: "ia", Title: pk.Title, Description: desc,
		Category: pk.Category, Subcategory: pk.Subcategory, Tags: append([]string(nil), pk.Tags...),
		Family: "ia." + pk.ID, Variant: "standard",
		Publisher: pk.Publisher, SourceURL: pk.SourceURL,
		Version: version, Published: yearMonth(last),
		Languages: langs, Coverage: Coverage{Scope: "none"},
		Format: "pdf",
		Files: []File{{Name: pk.ID + ".pdf", Size: est,
			Mirrors: []Mirror{{URL: p.base() + "/details/" + url.PathEscape(docs[0].Identifier)}}}},
		DownloadSize: est, InstalledSize: est, SizeEstimated: true,
		License:        pk.License,
		Capabilities:   Capabilities{FullTextSearch: true, TitleSearch: true},
		Media:          Media{Pictures: true, Detail: "full"},
		UpdateStrategy: UpdateReplace,
		Warnings:       append([]Warning(nil), pk.Warnings...),
		Stats:          map[string]int64{"items": int64(len(docs))},
		ProviderRef:    map[string]string{"pack": pk.ID},
	}
}

// Resolve implements Resolver: it lists the pack's items again and reads
// each item's metadata for the file to download, its size and SHA-1.
func (p *ArchiveOrgProvider) Resolve(ctx context.Context, f Fetcher, r Resource) (Resource, error) {
	rules, err := p.loadRules()
	if err != nil {
		return r, err
	}
	var pk *archivePack
	for i := range rules.Packs {
		if rules.Packs[i].ID == r.ProviderRef["pack"] {
			pk = &rules.Packs[i]
		}
	}
	if pk == nil {
		return r, fmt.Errorf("internet archive: %s is not a known pack in this version of Arcana", r.ID)
	}
	docs, err := p.search(ctx, f, *pk, 3)
	if err != nil {
		return r, err
	}
	docs = rules.usable(docs)
	if len(docs) == 0 {
		return r, errors.New("internet archive: the pack has no downloadable items")
	}

	files := make([]*File, len(docs))
	conc := p.Concurrency
	if conc <= 0 {
		conc = 2
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i, d := range docs {
		wg.Add(1)
		go func(i int, d archiveDoc) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			item, err := p.metadata(ctx, f, d.Identifier)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			if !rules.itemUsable(item) {
				return
			}
			if file, ok := p.pickDocument(d, item); ok {
				files[i] = &file
			}
		}(i, d)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if firstErr != nil {
		// A partial pack would install as if complete; retry later instead.
		return r, firstErr
	}
	out := r
	out.Files = nil
	var total int64
	for _, fl := range files {
		if fl != nil {
			out.Files = append(out.Files, *fl)
			total += fl.Size
		}
	}
	if len(out.Files) == 0 {
		return r, errors.New("internet archive: none of the pack's items has a document Arcana can open")
	}
	out.DownloadSize, out.InstalledSize, out.SizeEstimated = total, total, false
	out.Stats = map[string]int64{"items": int64(len(out.Files))}
	if err := out.Validate(); err != nil {
		return r, fmt.Errorf("internet archive: %w", err)
	}
	return out, nil
}

// ---------------------------------------------------------------- search

// archiveDoc is one search result.
type archiveDoc struct {
	Identifier  string
	Title       string
	Date        string
	PublicDate  string
	ItemSize    int64
	MediaType   string
	Collections []string
	Restricted  bool
}

func (p *ArchiveOrgProvider) search(ctx context.Context, f Fetcher, pk archivePack, attempts int) ([]archiveDoc, error) {
	max := pk.MaxItems
	if max <= 0 || max > archiveMaxPackItems {
		max = archiveMaxPackItems
	}
	q := url.Values{}
	q.Set("q", pk.Query)
	for _, fl := range []string{"identifier", "title", "date", "publicdate", "item_size", "mediatype", "collection", "access-restricted-item"} {
		q.Add("fl[]", fl)
	}
	q.Add("sort[]", "identifier asc")
	q.Set("rows", strconv.Itoa(max))
	q.Set("page", "1")
	q.Set("output", "json")
	data, err := p.get(ctx, f, p.base()+"/advancedsearch.php?"+q.Encode(), 16<<20, attempts)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	return parseArchiveSearch(data)
}

func parseArchiveSearch(data []byte) ([]archiveDoc, error) {
	var resp struct {
		Response struct {
			Docs []map[string]json.RawMessage `json:"docs"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("search results: %w", err)
	}
	var out []archiveDoc
	for _, m := range resp.Response.Docs {
		d := archiveDoc{
			Identifier:  jsonString(m["identifier"]),
			Title:       jsonString(m["title"]),
			Date:        jsonString(m["date"]),
			PublicDate:  jsonString(m["publicdate"]),
			MediaType:   jsonString(m["mediatype"]),
			Collections: jsonStrings(m["collection"]),
			Restricted:  isTrue(jsonString(m["access-restricted-item"])),
		}
		d.ItemSize, _ = strconv.ParseInt(jsonString(m["item_size"]), 10, 64)
		if !validIdentifier(d.Identifier) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].Identifier < out[j].Identifier
	})
	return out, nil
}

// usable drops results that are restricted, not texts, or in a blocked
// collection.
func (rules archiveRules) usable(in []archiveDoc) []archiveDoc {
	var out []archiveDoc
	for _, d := range in {
		if d.Restricted || d.MediaType != "texts" || rules.blocked(d.Collections) {
			continue
		}
		out = append(out, d)
	}
	return out
}

func (rules archiveRules) blocked(cols []string) bool {
	for _, c := range cols {
		for _, b := range rules.BlockedCollections {
			if strings.EqualFold(c, b) {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------- metadata

// archiveItem is the part of /metadata/{identifier} Arcana uses.
type archiveItem struct {
	Identifier string
	IsDark     bool
	Restricted bool
	Collection []string
	LicenseURL string
	Rights     string
	Files      []archiveFile
}

type archiveFile struct {
	Name    string
	Source  string
	Format  string
	Size    int64
	SHA1    string
	Private bool
}

func (p *ArchiveOrgProvider) metadata(ctx context.Context, f Fetcher, id string) (archiveItem, error) {
	data, err := p.get(ctx, f, p.base()+"/metadata/"+url.PathEscape(id), 8<<20, 3)
	if err != nil {
		return archiveItem{}, fmt.Errorf("metadata for %s: %w", id, err)
	}
	item, err := parseArchiveMetadata(data)
	if err != nil {
		return archiveItem{}, fmt.Errorf("metadata for %s: %w", id, err)
	}
	item.Identifier = id
	return item, nil
}

func parseArchiveMetadata(data []byte) (archiveItem, error) {
	var raw struct {
		IsDark   json.RawMessage              `json:"is_dark"`
		Metadata map[string]json.RawMessage   `json:"metadata"`
		Files    []map[string]json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return archiveItem{}, err
	}
	item := archiveItem{
		IsDark:     isTrue(jsonString(raw.IsDark)),
		Restricted: isTrue(jsonString(raw.Metadata["access-restricted-item"])),
		Collection: jsonStrings(raw.Metadata["collection"]),
		LicenseURL: jsonString(raw.Metadata["licenseurl"]),
		Rights:     jsonString(raw.Metadata["rights"]),
	}
	for _, m := range raw.Files {
		af := archiveFile{
			Name:    jsonString(m["name"]),
			Source:  jsonString(m["source"]),
			Format:  jsonString(m["format"]),
			SHA1:    strings.ToLower(jsonString(m["sha1"])),
			Private: isTrue(jsonString(m["private"])),
		}
		af.Size, _ = strconv.ParseInt(jsonString(m["size"]), 10, 64)
		item.Files = append(item.Files, af)
	}
	return item, nil
}

func (rules archiveRules) itemUsable(it archiveItem) bool {
	return !it.IsDark && !it.Restricted && !rules.blocked(it.Collection)
}

// documentFormats are archive.org file formats Arcana opens, best first.
// "Text PDF" carries an OCR text layer, so it is searchable.
var documentFormats = []string{"Text PDF", "Additional Text PDF", "Image Container PDF", "PDF", "EPUB"}

// pickDocument chooses the one file of an item that a person reads, and
// names it after the item so names in a pack cannot collide.
func (p *ArchiveOrgProvider) pickDocument(d archiveDoc, it archiveItem) (File, bool) {
	for _, format := range documentFormats {
		for _, af := range it.Files {
			if af.Format != format || af.Private || af.Size <= 0 || len(af.SHA1) != 40 || !hexRe.MatchString(af.SHA1) {
				continue
			}
			ext := strings.ToLower(path.Ext(af.Name))
			if ext != ".pdf" && ext != ".epub" {
				continue
			}
			name := it.Identifier + ext
			if fsutil.ValidateFileName(name) != nil {
				return File{}, false
			}
			return File{
				Name: name, Title: cleanText(d.Title, 200), Size: af.Size,
				Hashes:  map[string]string{"sha1": af.SHA1},
				Mirrors: []Mirror{{URL: p.base() + "/download/" + url.PathEscape(it.Identifier) + "/" + escapePath(af.Name)}},
			}, true
		}
	}
	return File{}, false
}

// ---------------------------------------------------------------- licenses

// ArchiveLicense maps an item's declared license URL to a license record.
// The record says the license was declared by the uploader and is not
// marked verified, so Validate keeps "permitted" claims at "unknown" until a
// person reviews them; noncommercial and no-derivatives terms are kept,
// because they only ever restrict. Items with no license are recorded as
// rights unknown, for personal use.
func ArchiveLicense(licenseURL, rights string) License {
	l := License{URL: licenseURL, Redistribution: RedistUnknown}
	u := strings.ToLower(strings.TrimSpace(licenseURL))
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	u = strings.TrimPrefix(u, "www.")
	u = strings.TrimSuffix(u, "/")
	switch {
	case strings.HasPrefix(u, "creativecommons.org/publicdomain/mark/"):
		l.ID, l.Name = "LicenseRef-PDM-1.0", "Public Domain Mark 1.0"
		l.Redistribution = RedistPermitted
	case strings.HasPrefix(u, "creativecommons.org/publicdomain/zero/"):
		l.ID, l.Name = "CC0-1.0", "CC0 1.0 Universal"
		l.Redistribution = RedistPermitted
	case strings.HasPrefix(u, "creativecommons.org/licenses/"):
		parts := strings.Split(strings.TrimPrefix(u, "creativecommons.org/licenses/"), "/")
		kind := parts[0]
		ver := ""
		if len(parts) > 1 {
			ver = parts[1]
		}
		if !ccKinds[kind] || !ccVersions[ver] {
			break
		}
		l.ID = "CC-" + strings.ToUpper(kind) + "-" + ver
		l.Name = "Creative Commons " + strings.ToUpper(kind) + " " + ver
		l.Redistribution = RedistPermitted
		if strings.Contains(kind, "nc") {
			l.Redistribution = RedistNonCommercial
		}
		l.NoDerivatives = strings.Contains(kind, "nd")
	}
	if l.ID == "" {
		l.ID = "LicenseRef-rights-unknown"
		l.Name = "No license stated"
		l.URL = ""
		l.Notes = "The Internet Archive item states no license. Arcana offers it because the archive makes it publicly downloadable; use it for personal reference only, and do not copy it to others or sell it."
		if r := cleanText(rights, 300); r != "" {
			l.Notes += " Rights statement on the item: " + r
		}
		return l
	}
	l.Notes = "License declared by the uploader on the Internet Archive; not reviewed by Arcana."
	return l
}

var ccKinds = map[string]bool{"by": true, "by-sa": true, "by-nd": true, "by-nc": true, "by-nc-sa": true, "by-nc-nd": true}
var ccVersions = map[string]bool{"1.0": true, "2.0": true, "2.5": true, "3.0": true, "4.0": true}

// ---------------------------------------------------------------- helpers

// get fetches with up to attempts tries, backing off between them, so a
// brief 429 or 503 from archive.org does not fail a download.
func (p *ArchiveOrgProvider) get(ctx context.Context, f Fetcher, u string, max int64, attempts int) ([]byte, error) {
	sleep := p.Sleep
	if sleep == nil {
		sleep = func(d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
			case <-t.C:
			}
		}
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			sleep(time.Duration(attempt*attempt) * 5 * time.Second)
		}
		var data []byte
		data, err = f.Get(ctx, u, max)
		if err == nil || errors.Is(err, ErrTooLarge) || ctx.Err() != nil {
			return data, err
		}
	}
	return nil, err
}

// validIdentifier accepts archive.org identifiers (letters, digits, '.',
// '-', '_'; at most 100 characters).
func validIdentifier(s string) bool {
	if s == "" || len(s) > 100 || s[0] == '.' || s[0] == '-' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// jsonString returns a JSON string, number or boolean as text, or the first
// element of an array.
func jsonString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return strconv.FormatBool(b)
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
		return jsonString(arr[0])
	}
	return ""
}

func jsonStrings(raw json.RawMessage) []string {
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		var out []string
		for _, a := range arr {
			if s := jsonString(a); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if s := jsonString(raw); s != "" {
		return []string{s}
	}
	return nil
}

func isTrue(s string) bool { return strings.EqualFold(s, "true") || s == "1" }

func archiveDate(s string) string {
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return ""
}

func yearMonth(s string) string {
	if len(s) >= 7 && s[4] == '-' {
		return s[:7]
	}
	if len(s) == 4 {
		return s
	}
	return ""
}
