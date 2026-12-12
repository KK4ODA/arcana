package catalog

import (
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KK4ODA/arcana/internal/fsutil"
)

// ArchiveOrgProvider offers material from the Internet Archive (archive.org)
// (ADR-0031): reviewed packs and series from DLARC, the Digital Library of
// Amateur Radio & Communications, and single items the user adds.
//
// A pack is one resource made of the archive.org items a reviewed search
// query selects. A series pack is split by decade into several resources
// ("73 Magazine, 1960s"). Catalog refresh runs one search per pack and
// estimates sizes; the files, their exact sizes and SHA-1 hashes are read
// from each item's metadata when the download starts (Resolve), so a pack
// always reflects what archive.org currently serves.
//
// A pack's license is either a reviewed rule (marked verified) or, for
// series whose items carry their own terms, derived from the items'
// declared licenses, never better than the strictest of them. Items that
// archive.org lends rather than serves (access-restricted, dark, or in a
// lending collection) are never offered.
type ArchiveOrgProvider struct {
	// BaseURL is the archive host, normally "https://archive.org". Tests
	// point it at a local server.
	BaseURL string
	// Concurrency bounds simultaneous metadata requests (default 2).
	Concurrency int
	// Items lists identifiers of single items the user added.
	Items func() []string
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
// resource, or one per decade.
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
	// MediaType is the archive.org media type of the items: "texts"
	// (default), "audio" or "image".
	MediaType string `json:"mediaType"`
	// SplitBy "decade" makes one resource per decade of the items' dates.
	SplitBy string `json:"splitBy"`
	// LicenseFrom "items" derives the license from the items' own
	// declarations instead of License.
	LicenseFrom string `json:"licenseFrom"`
}

func (pk archivePack) mediaType() string {
	if pk.MediaType == "" {
		return "texts"
	}
	return pk.MediaType
}

// archiveSizeFactor estimates the size of what Arcana downloads from
// archive.org's item_size, which also counts originals, page images and
// derivatives Arcana skips. Texts were measured on DLARC items in December
// 2026: NEETS module 1 is 1.6 % PDF, a 1945 CQ issue 5 %, a 1964 73 Magazine
// issue 9 %. Audio and images are rougher guesses; Resolve gives exact sizes.
var archiveSizeFactor = map[string]float64{"texts": 0.06, "audio": 0.3, "image": 0.5}

// archiveFormats maps a media type to Arcana's resource format.
var archiveFormats = map[string]string{"texts": "pdf", "audio": "audio", "image": "image"}

// archiveMaxPackItems caps a pack so one query cannot turn into thousands of
// metadata requests; archiveMaxUserItems caps the items a user can add.
const (
	archiveMaxPackItems = 1000
	archiveMaxUserItems = 500
	archiveMaxItemFiles = 200
)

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

func (p *ArchiveOrgProvider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Fetch implements Provider: one search per reviewed pack, then the
// metadata of each item the user added.
func (p *ArchiveOrgProvider) Fetch(ctx context.Context, f Fetcher) ([]Resource, error) {
	if !isHTTPURL(p.base()) {
		return nil, errors.New("internet archive: invalid base URL")
	}
	rules, err := p.loadRules()
	if err != nil {
		return nil, fmt.Errorf("internet archive rules: %w", err)
	}
	verified := p.now().UTC().Truncate(time.Second)
	var out []Resource
	var errs []error
	reached := false
	for _, pk := range rules.Packs {
		// One attempt per pack: a refresh while offline should fail fast,
		// not wait out retries for every pack.
		docs, err := p.search(ctx, f, pk.Query, pk.MaxItems, 1)
		if err != nil {
			if !reached {
				// The archive is unreachable; the other packs would fail too.
				return nil, fmt.Errorf("internet archive: %w", err)
			}
			errs = append(errs, fmt.Errorf("%s: %w", pk.ID, err))
			continue
		}
		reached = true
		docs = rules.usable(docs, pk.mediaType())
		for _, g := range groupDocs(pk, docs) {
			r := p.packResource(pk, g)
			r.LastVerified = &verified
			out = append(out, r)
		}
	}
	if p.Items != nil {
		ids := p.Items()
		if len(ids) > archiveMaxUserItems {
			ids = ids[:archiveMaxUserItems]
		}
		for _, id := range ids {
			r, err := p.ItemResource(ctx, f, id)
			if err != nil {
				// Keep the rest of the catalog; the item reappears when the
				// archive serves it again.
				errs = append(errs, err)
				continue
			}
			r.LastVerified = &verified
			out = append(out, r)
		}
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("internet archive: %w", errors.Join(errs...))
	}
	return out, nil
}

// docGroup is the part of a pack that becomes one resource.
type docGroup struct {
	key  string // "" for an unsplit pack, "1960s" or "undated"
	docs []archiveDoc
}

// groupDocs splits a pack's items by decade if the pack asks for it.
func groupDocs(pk archivePack, docs []archiveDoc) []docGroup {
	if len(docs) == 0 {
		return nil
	}
	if pk.SplitBy != "decade" {
		return []docGroup{{docs: docs}}
	}
	byKey := map[string]*docGroup{}
	var keys []string
	for _, d := range docs {
		key := decadeOf(d.Date)
		g, ok := byKey[key]
		if !ok {
			g = &docGroup{key: key}
			byKey[key] = g
			keys = append(keys, key)
		}
		g.docs = append(g.docs, d)
	}
	sort.Strings(keys)
	out := make([]docGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	return out
}

func decadeOf(date string) string {
	if len(date) < 4 {
		return "undated"
	}
	y, err := strconv.Atoi(date[:4])
	if err != nil || y < 1800 || y > 2200 {
		return "undated"
	}
	return fmt.Sprintf("%ds", y/10*10)
}

func (g docGroup) contains(d archiveDoc) bool {
	return g.key == "" || decadeOf(d.Date) == g.key
}

// packResource describes a pack (or one decade of it) from search results.
// Its single placeholder file is replaced by the real files at download
// time (Resolve).
func (p *ArchiveOrgProvider) packResource(pk archivePack, g docGroup) Resource {
	docs := g.docs
	var est int64
	latest, last := "", ""
	for _, d := range docs {
		est += int64(float64(d.ItemSize) * archiveSizeFactor[pk.mediaType()])
		if d.PublicDate > latest {
			latest = d.PublicDate
		}
		if d.Date > last {
			last = d.Date
		}
	}
	version := archiveDate(latest)
	if version == "" {
		version = "1"
	}
	id, title := "ia."+pk.ID, pk.Title
	ref := map[string]string{"pack": pk.ID}
	if g.key != "" {
		id += "-" + g.key
		ref["group"] = g.key
		if g.key == "undated" {
			title += ", undated"
		} else {
			title += ", " + g.key
		}
	}
	desc := strings.TrimSpace(pk.Description + fmt.Sprintf(" %d items from the Internet Archive.", len(docs)))
	langs := append([]string(nil), pk.Languages...)
	if len(langs) == 0 {
		langs = []string{"en"}
	}
	lic := pk.License
	if pk.LicenseFrom == "items" {
		lic = licenseFromDocs(docs)
	}
	warnings := append([]Warning(nil), pk.Warnings...)
	if lic.ID == RightsUnknownID {
		warnings = append(warnings, rightsUnknownWarning)
	}
	format := archiveFormats[pk.mediaType()]
	return Resource{
		ID: id, Provider: "ia", Title: title, Description: desc,
		Category: pk.Category, Subcategory: pk.Subcategory, Tags: append([]string(nil), pk.Tags...),
		Family: id, Variant: "standard",
		Publisher: pk.Publisher, SourceURL: pk.SourceURL,
		Version: version, Published: yearMonth(last),
		Languages: langs, Coverage: Coverage{Scope: "none"},
		Format: format,
		Files: []File{{Name: pk.ID + placeholderExt[format], Size: est,
			Mirrors: []Mirror{{URL: p.base() + "/details/" + url.PathEscape(docs[0].Identifier)}}}},
		DownloadSize: est, InstalledSize: est, SizeEstimated: true,
		License:        lic,
		Capabilities:   Capabilities{FullTextSearch: format == "pdf", TitleSearch: format == "pdf"},
		Media:          Media{Pictures: format != "audio", Detail: "full"},
		UpdateStrategy: UpdateReplace,
		Warnings:       warnings,
		Stats:          map[string]int64{"items": int64(len(docs))},
		ProviderRef:    ref,
	}
}

var placeholderExt = map[string]string{"pdf": ".pdf", "audio": ".mp3", "image": ".jpg"}

// RightsUnknownID is the license ID of items whose source states no
// license. They are for the owner's personal use: never in collections or
// drive exports.
const RightsUnknownID = "LicenseRef-rights-unknown"

var rightsUnknownWarning = Warning{Kind: "license", Text: "The source states no license for some or all of these items. They are offered for personal reference only: do not copy them to others or sell them."}

// licenseFromDocs derives one license for a group of items: their common
// declared license, or "rights unknown" when they differ or any states
// none. No-derivatives terms of any item carry over.
func licenseFromDocs(docs []archiveDoc) License {
	var first License
	same := true
	nd, nc := false, false
	for i, d := range docs {
		l := ArchiveLicense(d.LicenseURL, "")
		nd = nd || l.NoDerivatives
		nc = nc || l.Redistribution == RedistNonCommercial
		if i == 0 {
			first = l
		} else if l.ID != first.ID {
			same = false
		}
	}
	if same {
		return first
	}
	l := ArchiveLicense("", "")
	l.Notes = "The items in this pack carry different licenses, or none; each item's own terms are on its archive.org page. Use them for personal reference only, and do not copy them to others or sell them."
	l.NoDerivatives = nd
	if nc {
		l.Notes += " Some items allow only noncommercial use."
	}
	return l
}

// Resolve implements Resolver. For a pack it lists the items again and
// reads each item's metadata for the files to download, their sizes and
// SHA-1. A single item's files are already exact.
func (p *ArchiveOrgProvider) Resolve(ctx context.Context, f Fetcher, r Resource) (Resource, error) {
	if r.ProviderRef["item"] != "" {
		return r, nil
	}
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
	all, err := p.search(ctx, f, pk.Query, pk.MaxItems, 3)
	if err != nil {
		return r, err
	}
	g := docGroup{key: r.ProviderRef["group"]}
	var docs []archiveDoc
	for _, d := range rules.usable(all, pk.mediaType()) {
		if g.contains(d) {
			docs = append(docs, d)
		}
	}
	if len(docs) == 0 {
		return r, errors.New("internet archive: the pack has no downloadable items")
	}

	perItem := make([][]File, len(docs))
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
			perItem[i] = p.pickFiles(pk.mediaType(), d.Title, d.Date, item)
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
	items := 0
	var total int64
	for _, fs := range perItem {
		if len(fs) > 0 {
			items++
		}
		for _, fl := range fs {
			out.Files = append(out.Files, fl)
			total += fl.Size
		}
	}
	if len(out.Files) == 0 {
		return r, errors.New("internet archive: none of the pack's items has a file Arcana can open")
	}
	out.DownloadSize, out.InstalledSize, out.SizeEstimated = total, total, false
	out.Stats = map[string]int64{"items": int64(items)}
	if err := out.Validate(); err != nil {
		return r, fmt.Errorf("internet archive: %w", err)
	}
	return out, nil
}

// ---------------------------------------------------------------- items

// ItemResource describes one archive.org item as a resource with exact
// files, for items the user adds. It refuses items archive.org does not
// serve publicly and items Arcana cannot open.
func (p *ArchiveOrgProvider) ItemResource(ctx context.Context, f Fetcher, identifier string) (Resource, error) {
	if !validIdentifier(identifier) {
		return Resource{}, fmt.Errorf("%q is not an Internet Archive identifier", identifier)
	}
	rules, err := p.loadRules()
	if err != nil {
		return Resource{}, err
	}
	it, err := p.metadata(ctx, f, identifier)
	if err != nil {
		return Resource{}, err
	}
	switch {
	case it.IsDark || len(it.Files) == 0:
		return Resource{}, fmt.Errorf("%s: the Internet Archive does not serve this item", identifier)
	case it.Restricted || rules.blocked(it.Collection):
		return Resource{}, fmt.Errorf("%s: the Internet Archive only lends this item; it cannot be downloaded", identifier)
	}
	format, ok := archiveFormats[it.MediaType]
	if !ok {
		return Resource{}, fmt.Errorf("%s: Arcana cannot open %q items yet (texts, audio and images only)", identifier, it.MediaType)
	}
	title := it.Title
	if title == "" {
		title = identifier
	}
	files := p.pickFiles(it.MediaType, title, it.Date, it)
	if len(files) == 0 {
		return Resource{}, fmt.Errorf("%s: the item has no file Arcana can open with a published checksum", identifier)
	}
	var total int64
	for _, fl := range files {
		total += fl.Size
	}
	version := archiveDate(it.PublicDate)
	if version == "" {
		version = "1"
	}
	lic := ArchiveLicense(it.LicenseURL, it.Rights)
	var warnings []Warning
	if lic.ID == RightsUnknownID {
		warnings = append(warnings, rightsUnknownWarning)
	}
	category := CategoryReference
	for _, c := range it.Collection {
		if strings.HasPrefix(strings.ToLower(c), "dlarc") {
			category = CategoryRadio
		}
	}
	langs := []string{"und"}
	if l := iso639(it.Language); l != "" {
		langs = []string{l}
	}
	id := ItemResourceID(identifier)
	r := Resource{
		ID: id, Provider: "ia", Title: title, Description: it.Description,
		Category: category, Subcategory: "internet-archive", Tags: []string{"internet archive"},
		Family: id, Variant: "standard",
		Publisher: it.Publisher, Creator: it.Creator,
		SourceURL: p.base() + "/details/" + url.PathEscape(identifier),
		Version:   version, Published: yearMonth(it.Date),
		Languages: langs, Coverage: Coverage{Scope: "none"},
		Format: format, Files: files,
		DownloadSize: total, InstalledSize: total,
		License:        lic,
		Capabilities:   Capabilities{FullTextSearch: format == "pdf", TitleSearch: format == "pdf"},
		Media:          Media{Pictures: format != "audio", Detail: "full"},
		UpdateStrategy: UpdateReplace,
		Warnings:       warnings,
		Stats:          map[string]int64{"items": 1},
		ProviderRef:    map[string]string{"item": identifier},
	}
	if err := r.Validate(); err != nil {
		return Resource{}, fmt.Errorf("%s: %w", identifier, err)
	}
	return r, nil
}

// ItemResourceID is the resource ID of a single item. IDs are lower case;
// an identifier with capitals gets a short hash so two identifiers that
// differ only in case do not collide.
func ItemResourceID(identifier string) string {
	low := strings.ToLower(identifier)
	id := "ia.item-" + low
	if low != identifier {
		sum := sha1.Sum([]byte(identifier))
		id += "-" + hex.EncodeToString(sum[:3])
	}
	return id
}

// ParseItemRef accepts an archive.org item link (".../details/<id>",
// ".../download/<id>/...") or a bare identifier.
func ParseItemRef(s string) (string, error) {
	s = strings.TrimSpace(s)
	if validIdentifier(s) {
		return s, nil
	}
	if low := strings.ToLower(s); strings.HasPrefix(low, "archive.org/") || strings.HasPrefix(low, "www.archive.org/") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("%q is not an Internet Archive link or identifier", s)
	}
	host := strings.ToLower(u.Hostname())
	if host != "archive.org" && host != "www.archive.org" {
		return "", errors.New("only links to archive.org items can be added")
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(parts) >= 2 && (parts[0] == "details" || parts[0] == "download" || parts[0] == "embed") {
		if id, err := url.PathUnescape(parts[1]); err == nil && validIdentifier(id) {
			return id, nil
		}
	}
	return "", fmt.Errorf("%q does not name an Internet Archive item", s)
}

// ---------------------------------------------------------------- search

// archiveDoc is one search result.
type archiveDoc struct {
	Identifier  string
	Title       string
	Creator     string
	Date        string
	PublicDate  string
	ItemSize    int64
	MediaType   string
	Collections []string
	LicenseURL  string
	Restricted  bool
}

func (p *ArchiveOrgProvider) search(ctx context.Context, f Fetcher, query string, max, attempts int) ([]archiveDoc, error) {
	docs, _, err := p.searchPage(ctx, f, query, max, 1, "identifier asc", attempts)
	return docs, err
}

func (p *ArchiveOrgProvider) searchPage(ctx context.Context, f Fetcher, query string, rows, page int, sortBy string, attempts int) ([]archiveDoc, int, error) {
	if rows <= 0 || rows > archiveMaxPackItems {
		rows = archiveMaxPackItems
	}
	q := url.Values{}
	q.Set("q", query)
	for _, fl := range []string{"identifier", "title", "creator", "date", "publicdate", "item_size", "mediatype", "collection", "licenseurl", "access-restricted-item"} {
		q.Add("fl[]", fl)
	}
	if sortBy != "" {
		q.Add("sort[]", sortBy)
	}
	q.Set("rows", strconv.Itoa(rows))
	q.Set("page", strconv.Itoa(page))
	q.Set("output", "json")
	data, err := p.get(ctx, f, p.base()+"/advancedsearch.php?"+q.Encode(), 16<<20, attempts)
	if err != nil {
		return nil, 0, fmt.Errorf("search: %w", err)
	}
	return parseArchiveSearch(data)
}

func parseArchiveSearch(data []byte) ([]archiveDoc, int, error) {
	var resp struct {
		Response struct {
			NumFound int                          `json:"numFound"`
			Docs     []map[string]json.RawMessage `json:"docs"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, 0, fmt.Errorf("search results: %w", err)
	}
	var out []archiveDoc
	for _, m := range resp.Response.Docs {
		d := archiveDoc{
			Identifier:  jsonString(m["identifier"]),
			Title:       cleanText(jsonString(m["title"]), 200),
			Creator:     cleanText(jsonString(m["creator"]), 200),
			Date:        jsonString(m["date"]),
			PublicDate:  jsonString(m["publicdate"]),
			MediaType:   jsonString(m["mediatype"]),
			Collections: jsonStrings(m["collection"]),
			LicenseURL:  jsonString(m["licenseurl"]),
			Restricted:  isTrue(jsonString(m["access-restricted-item"])),
		}
		d.ItemSize, _ = strconv.ParseInt(jsonString(m["item_size"]), 10, 64)
		if !validIdentifier(d.Identifier) {
			continue
		}
		out = append(out, d)
	}
	return out, resp.Response.NumFound, nil
}

// usable drops results that are restricted, of another media type, or in
// a blocked collection, and orders the rest by date.
func (rules archiveRules) usable(in []archiveDoc, mediaType string) []archiveDoc {
	var out []archiveDoc
	for _, d := range in {
		if d.Restricted || d.MediaType != mediaType || rules.blocked(d.Collections) {
			continue
		}
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].Identifier < out[j].Identifier
	})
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

// SearchQuery is a user's search of archive.org.
type SearchQuery struct {
	Text string
	// MediaType is "texts", "audio", "image" or "" for all three.
	MediaType string
	// Collection limits results to one collection ("dlarc").
	Collection string
	// IncludeUnlicensed adds items that state no license.
	IncludeUnlicensed bool
	Page              int
}

// SearchHit is one item in a user's search, with the license Arcana would
// record.
type SearchHit struct {
	Identifier   string  `json:"identifier"`
	ResourceID   string  `json:"resourceId"`
	Title        string  `json:"title"`
	Creator      string  `json:"creator,omitempty"`
	Date         string  `json:"date,omitempty"`
	MediaType    string  `json:"mediaType"`
	SizeEstimate int64   `json:"sizeEstimate"`
	License      License `json:"license"`
	SourceURL    string  `json:"sourceUrl"`
	InDLARC      bool    `json:"inDlarc"`
}

// Search runs a user's search of archive.org. Lending, restricted and
// blocked items never appear; neither do media types Arcana cannot open.
func (p *ArchiveOrgProvider) Search(ctx context.Context, f Fetcher, q SearchQuery) ([]SearchHit, int, error) {
	rules, err := p.loadRules()
	if err != nil {
		return nil, 0, err
	}
	text := strings.Map(func(r rune) rune {
		switch r {
		case '(', ')', '[', ']', '{', '}', '\\', '"':
			return ' '
		}
		if r < 0x20 {
			return ' '
		}
		return r
	}, q.Text)
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 200 {
		text = text[:200]
	}
	if text == "" && q.Collection == "" {
		return nil, 0, errors.New("enter words to search for")
	}
	var parts []string
	if text != "" {
		parts = append(parts, "("+text+")")
	}
	switch q.MediaType {
	case "texts", "audio", "image":
		parts = append(parts, "mediatype:"+q.MediaType)
	case "":
		parts = append(parts, "mediatype:(texts OR audio OR image)")
	default:
		return nil, 0, fmt.Errorf("unknown media type %q", q.MediaType)
	}
	if q.Collection != "" {
		if !validIdentifier(q.Collection) {
			return nil, 0, errors.New("invalid collection")
		}
		parts = append(parts, "collection:"+q.Collection)
	}
	if !q.IncludeUnlicensed {
		parts = append(parts, "licenseurl:*")
	}
	parts = append(parts, "-access-restricted-item:true")
	if len(rules.BlockedCollections) > 0 {
		parts = append(parts, "-collection:("+strings.Join(rules.BlockedCollections, " OR ")+")")
	}
	page := q.Page
	if page < 1 {
		page = 1
	}
	if page > 50 {
		page = 50
	}
	docs, total, err := p.searchPage(ctx, f, strings.Join(parts, " AND "), 50, page, "", 1)
	if err != nil {
		return nil, 0, err
	}
	var out []SearchHit
	for _, d := range docs {
		if d.Restricted || rules.blocked(d.Collections) || archiveFormats[d.MediaType] == "" {
			continue
		}
		if !q.IncludeUnlicensed && d.LicenseURL == "" {
			continue
		}
		h := SearchHit{Identifier: d.Identifier, ResourceID: ItemResourceID(d.Identifier), Title: d.Title, Creator: d.Creator,
			Date: yearMonth(d.Date), MediaType: d.MediaType,
			SizeEstimate: int64(float64(d.ItemSize) * archiveSizeFactor[d.MediaType]),
			License:      ArchiveLicense(d.LicenseURL, ""),
			SourceURL:    p.base() + "/details/" + url.PathEscape(d.Identifier)}
		if h.Title == "" {
			h.Title = d.Identifier
		}
		for _, c := range d.Collections {
			h.InDLARC = h.InDLARC || strings.HasPrefix(strings.ToLower(c), "dlarc")
		}
		out = append(out, h)
	}
	return out, total, nil
}

// ---------------------------------------------------------------- metadata

// archiveItem is the part of /metadata/{identifier} Arcana uses.
type archiveItem struct {
	Identifier  string
	IsDark      bool
	Restricted  bool
	MediaType   string
	Title       string
	Description string
	Creator     string
	Publisher   string
	Date        string
	PublicDate  string
	Language    string
	Collection  []string
	LicenseURL  string
	Rights      string
	Files       []archiveFile
}

type archiveFile struct {
	Name    string
	Title   string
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
	m := raw.Metadata
	item := archiveItem{
		IsDark:      isTrue(jsonString(raw.IsDark)),
		Restricted:  isTrue(jsonString(m["access-restricted-item"])),
		MediaType:   jsonString(m["mediatype"]),
		Title:       cleanText(jsonString(m["title"]), 200),
		Description: cleanText(stripTags(jsonString(m["description"])), 2000),
		Creator:     cleanText(jsonString(m["creator"]), 200),
		Publisher:   cleanText(jsonString(m["publisher"]), 200),
		Date:        jsonString(m["date"]),
		PublicDate:  jsonString(m["publicdate"]),
		Language:    jsonString(m["language"]),
		Collection:  jsonStrings(m["collection"]),
		LicenseURL:  jsonString(m["licenseurl"]),
		Rights:      cleanText(stripTags(jsonString(m["rights"])), 500),
	}
	for _, fm := range raw.Files {
		af := archiveFile{
			Name:    jsonString(fm["name"]),
			Title:   cleanText(jsonString(fm["title"]), 200),
			Source:  jsonString(fm["source"]),
			Format:  jsonString(fm["format"]),
			SHA1:    strings.ToLower(jsonString(fm["sha1"])),
			Private: isTrue(jsonString(fm["private"])),
		}
		af.Size, _ = strconv.ParseInt(jsonString(fm["size"]), 10, 64)
		item.Files = append(item.Files, af)
	}
	return item, nil
}

func (rules archiveRules) itemUsable(it archiveItem) bool {
	return !it.IsDark && !it.Restricted && !rules.blocked(it.Collection)
}

// fileFormat is an archive.org file format Arcana opens, with the
// extensions accepted for it.
type fileFormat struct {
	format string
	exts   []string
}

// fileFormats lists, per media type, the formats Arcana opens, best first.
// "Text PDF" carries an OCR text layer, so it is searchable.
var fileFormats = map[string][]fileFormat{
	"texts": {{"Text PDF", []string{".pdf"}}, {"Additional Text PDF", []string{".pdf"}}, {"Image Container PDF", []string{".pdf"}},
		{"PDF", []string{".pdf"}}, {"EPUB", []string{".epub"}}},
	"audio": {{"VBR MP3", []string{".mp3"}}, {"MP3", []string{".mp3"}}, {"128Kbps MP3", []string{".mp3"}}, {"64Kbps MP3", []string{".mp3"}}},
	"image": {{"JPEG", []string{".jpg", ".jpeg"}}, {"PNG", []string{".png"}}},
}

// pickFiles chooses what a person reads, hears or looks at in an item: one
// document for texts, every MP3 of the best available quality for audio,
// every JPEG or PNG for images. Private files and files without a published
// SHA-1 are skipped. Files are named after the item so names in a pack
// cannot collide.
func (p *ArchiveOrgProvider) pickFiles(mediaType, title, date string, it archiveItem) []File {
	for _, ff := range fileFormats[mediaType] {
		var chosen []archiveFile
		for _, af := range it.Files {
			if af.Format != ff.format || af.Private || af.Size <= 0 || len(af.SHA1) != 40 || !hexRe.MatchString(af.SHA1) {
				continue
			}
			ext := strings.ToLower(path.Ext(af.Name))
			for _, e := range ff.exts {
				if ext == e {
					chosen = append(chosen, af)
					break
				}
			}
		}
		if len(chosen) == 0 {
			continue
		}
		if mediaType == "texts" {
			chosen = chosen[:1]
		}
		sort.SliceStable(chosen, func(i, j int) bool { return chosen[i].Name < chosen[j].Name })
		if len(chosen) > archiveMaxItemFiles {
			chosen = chosen[:archiveMaxItemFiles]
		}
		var out []File
		for i, af := range chosen {
			ext := strings.ToLower(path.Ext(af.Name))
			if ext == ".jpeg" {
				ext = ".jpg"
			}
			name := it.Identifier + ext
			t := title
			if len(chosen) > 1 {
				name = fmt.Sprintf("%s-%03d%s", it.Identifier, i+1, ext)
				if af.Title != "" {
					t = title + ": " + af.Title
				} else {
					t = fmt.Sprintf("%s (%d of %d)", title, i+1, len(chosen))
				}
			}
			if fsutil.ValidateFileName(name) != nil {
				return nil
			}
			out = append(out, File{
				Name: name, Title: cleanText(t, 200), Date: archiveDayOrMonth(date), Size: af.Size,
				Hashes:  map[string]string{"sha1": af.SHA1},
				Mirrors: []Mirror{{URL: p.base() + "/download/" + url.PathEscape(it.Identifier) + "/" + escapePath(af.Name)}},
			})
		}
		return out
	}
	return nil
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
		l.ID = RightsUnknownID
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
		if err == nil || errors.Is(err, ErrTooLarge) || ctx.Err() != nil || clientError.MatchString(err.Error()) {
			return data, err
		}
	}
	return nil, err
}

// clientError matches HTTPFetcher's error for a 4xx answer, which trying
// again will not change.
var clientError = regexp.MustCompile(`: 4\d\d [^:]*$`)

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

// stripTags removes HTML tags from archive.org descriptions, which Arcana
// shows as text.
func stripTags(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '<':
			depth++
			b.WriteRune(' ')
		case r == '>' && depth > 0:
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	out := b.String()
	for _, e := range [][2]string{{"&nbsp;", " "}, {"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", "\""}, {"&#39;", "'"}, {"&amp;", "&"}} {
		out = strings.ReplaceAll(out, e[0], e[1])
	}
	return out
}

// iso639 maps archive.org's language field ("eng", "English", "en") to a
// BCP 47 tag, or "" when unsure.
func iso639(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "eng", "en", "english":
		return "en"
	case "spa", "es", "spanish":
		return "es"
	case "fre", "fra", "fr", "french":
		return "fr"
	case "ger", "deu", "de", "german":
		return "de"
	case "ita", "it", "italian":
		return "it"
	case "por", "pt", "portuguese":
		return "pt"
	case "dut", "nld", "nl", "dutch":
		return "nl"
	case "pol", "pl", "polish":
		return "pl"
	case "rus", "ru", "russian":
		return "ru"
	case "jpn", "ja", "japanese":
		return "ja"
	}
	return ""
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

// archiveDayOrMonth keeps "YYYY-MM-DD", "YYYY-MM" or "YYYY" of an
// archive.org date.
func archiveDayOrMonth(s string) string {
	if d := archiveDate(s); d != "" {
		return d
	}
	return yearMonth(s)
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
