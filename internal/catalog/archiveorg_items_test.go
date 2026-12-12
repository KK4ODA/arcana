package catalog

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

func TestDecadeGrouping(t *testing.T) {
	for in, want := range map[string]string{"1964-03-01": "1960s", "1969": "1960s", "2001-01": "2000s", "": "undated", "19xx": "undated", "0800": "undated"} {
		if got := decadeOf(in); got != want {
			t.Errorf("decadeOf(%q) = %q, want %q", in, got, want)
		}
	}
	docs := []archiveDoc{{Identifier: "a", Date: "1971"}, {Identifier: "b", Date: "1964"}, {Identifier: "c"}, {Identifier: "d", Date: "1965"}}
	if g := groupDocs(archivePack{}, docs); len(g) != 1 || len(g[0].docs) != 4 || g[0].key != "" {
		t.Fatalf("unsplit pack: %+v", g)
	}
	g := groupDocs(archivePack{SplitBy: "decade"}, docs)
	var keys []string
	for _, x := range g {
		keys = append(keys, x.key)
	}
	if strings.Join(keys, ",") != "1960s,1970s,undated" || len(g[0].docs) != 2 {
		t.Fatalf("groups %v, first %d", keys, len(g[0].docs))
	}
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test"}
	r := p.packResource(archivePack{ID: "dlarc-73", Title: "73 Magazine", Description: "Issues.", Category: CategoryRadio, LicenseFrom: "items"}, g[0])
	if r.ID != "ia.dlarc-73-1960s" || r.Title != "73 Magazine, 1960s" || r.ProviderRef["group"] != "1960s" {
		t.Fatalf("pack resource %s %q %v", r.ID, r.Title, r.ProviderRef)
	}
	if r.License.ID != "LicenseRef-rights-unknown" || len(r.Warnings) != 1 || r.Warnings[0].Kind != "license" {
		t.Fatalf("items without a license must be marked rights unknown: %+v %+v", r.License, r.Warnings)
	}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLicenseFromDocs(t *testing.T) {
	pd := "http://creativecommons.org/publicdomain/mark/1.0/"
	ncnd := "https://creativecommons.org/licenses/by-nc-nd/4.0/"
	if l := licenseFromDocs([]archiveDoc{{LicenseURL: pd}, {LicenseURL: pd}}); l.Redistribution != RedistPermitted && l.Redistribution != RedistUnknown || l.ID == "LicenseRef-rights-unknown" {
		t.Errorf("common public domain mark: %+v", l)
	}
	l := licenseFromDocs([]archiveDoc{{LicenseURL: ncnd}, {LicenseURL: ncnd}})
	if !l.NoDerivatives || l.Redistribution != RedistNonCommercial {
		t.Errorf("common BY-NC-ND: %+v", l)
	}
	l = licenseFromDocs([]archiveDoc{{LicenseURL: ncnd}, {}})
	if l.ID != "LicenseRef-rights-unknown" || !l.NoDerivatives || !strings.Contains(l.Notes, "noncommercial") {
		t.Errorf("mixed licenses must be rights unknown and keep ND and NC terms: %+v", l)
	}
}

func TestParseItemRef(t *testing.T) {
	ok := map[string]string{
		"73-magazine-1964-01":                                        "73-magazine-1964-01",
		" https://archive.org/details/NEETSModule01 ":                "NEETSModule01",
		"https://archive.org/details/NEETSModule01/page/n5/mode/2up": "NEETSModule01",
		"http://www.archive.org/download/foo_bar/foo.pdf":            "foo_bar",
		"archive.org/details/qst-1":                                  "qst-1",
		"https://archive.org/embed/twiar-1234":                       "twiar-1234",
	}
	for in, want := range ok {
		if got, err := ParseItemRef(in); err != nil || got != want {
			t.Errorf("ParseItemRef(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "https://example.com/details/foo", "https://archive.org/search?query=x", "ftp://archive.org/details/x", "../etc", "https://archive.org/details/..%2Fetc"} {
		if got, err := ParseItemRef(in); err == nil {
			t.Errorf("ParseItemRef(%q) = %q, want an error", in, got)
		}
	}
}

func TestItemResourceID(t *testing.T) {
	if got := ItemResourceID("cq-1950-01"); got != "ia.item-cq-1950-01" {
		t.Errorf("lower-case id: %s", got)
	}
	a, b := ItemResourceID("NEETSModule01"), ItemResourceID("neetsmodule01")
	if a == b || !strings.HasPrefix(a, "ia.item-neetsmodule01-") || !idRe.MatchString(a) {
		t.Errorf("ids that differ in case must not collide: %s %s", a, b)
	}
}

func itemFetcher() *iaFetcher {
	return &iaFetcher{metadata: map[string]string{
		"twiar-1000": `{"metadata":{"mediatype":"audio","title":"This Week in Amateur Radio 1000","date":"2019-06-01","collection":["dlarc","twiar"],"licenseurl":"https://creativecommons.org/licenses/by-nc-nd/4.0/","language":"eng","description":"<p>News</p>"},
			"files":[{"name":"twiar1000.flac","format":"Flac","size":"900","sha1":"1111111111111111111111111111111111111111"},
			{"name":"part1.mp3","format":"VBR MP3","size":"100","sha1":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"Hour one"},
			{"name":"part2.mp3","format":"VBR MP3","size":"120","sha1":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}]}`,
		"qsl-w1aw": `{"metadata":{"mediatype":"image","title":"W1AW card","collection":["badger-amateur-radio-qsl","dlarc"]},
			"files":[{"name":"front.jpg","format":"JPEG","size":"50","sha1":"cccccccccccccccccccccccccccccccccccccccc"}]}`,
		"lent-book":  `{"metadata":{"mediatype":"texts","title":"A lent book","collection":["inlibrary"]},"files":[{"name":"b.pdf","format":"Text PDF","size":"5","sha1":"dddddddddddddddddddddddddddddddddddddddd"}]}`,
		"restricted": `{"metadata":{"mediatype":"texts","title":"R","access-restricted-item":"true"},"files":[{"name":"b.pdf","format":"Text PDF","size":"5","sha1":"dddddddddddddddddddddddddddddddddddddddd"}]}`,
		"dark":       `{"is_dark":true,"metadata":{},"files":[]}`,
		"a-film":     `{"metadata":{"mediatype":"movies","title":"Film"},"files":[{"name":"f.mp4","format":"MPEG4","size":"5","sha1":"dddddddddddddddddddddddddddddddddddddddd"}]}`,
		"no-hash":    `{"metadata":{"mediatype":"texts","title":"No hash"},"files":[{"name":"b.pdf","format":"Text PDF","size":"5"}]}`,
	}}
}

func TestItemResource(t *testing.T) {
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test"}
	ctx := context.Background()
	r, err := p.ItemResource(ctx, itemFetcher(), "twiar-1000")
	if err != nil {
		t.Fatal(err)
	}
	if r.Format != "audio" || len(r.Files) != 2 || r.DownloadSize != 220 || r.Category != CategoryRadio || r.Languages[0] != "en" {
		t.Fatalf("audio item: %+v", r)
	}
	if r.Files[0].Title == "" || !strings.Contains(r.Files[0].Title, "Hour one") || r.Files[0].Mirrors[0].URL != "https://ia.test/download/twiar-1000/part1.mp3" {
		t.Errorf("first file: %+v", r.Files[0])
	}
	if !r.License.NoDerivatives || r.License.Redistribution != RedistNonCommercial || len(r.Warnings) != 0 || r.ProviderRef["item"] != "twiar-1000" {
		t.Errorf("license %+v, warnings %v", r.License, r.Warnings)
	}
	img, err := p.ItemResource(ctx, itemFetcher(), "qsl-w1aw")
	if err != nil {
		t.Fatal(err)
	}
	if img.Format != "image" || img.License.ID != "LicenseRef-rights-unknown" || len(img.Warnings) != 1 {
		t.Errorf("an image with no license must be marked for personal use: %+v %v", img.License, img.Warnings)
	}
	for id, want := range map[string]string{"lent-book": "lends", "restricted": "lends", "dark": "does not serve", "a-film": "cannot open", "no-hash": "checksum", "missing": "metadata"} {
		if _, err := p.ItemResource(ctx, itemFetcher(), id); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", id, err, want)
		}
	}
	// Resolving an item returns it as it is, without more requests.
	f := itemFetcher()
	if got, err := p.Resolve(ctx, f, r); err != nil || len(got.Files) != 2 || len(f.calls) != 0 {
		t.Errorf("resolve item: %v, %d calls", err, len(f.calls))
	}
}

func TestArchiveSearchQuery(t *testing.T) {
	f := &iaFetcher{search: map[string]string{}}
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test"}
	ctx := context.Background()
	if _, _, err := p.Search(ctx, f, SearchQuery{}); err == nil {
		t.Fatal("an empty search must be refused")
	}
	if _, _, err := p.Search(ctx, f, SearchQuery{Text: "x", MediaType: "movies"}); err == nil {
		t.Fatal("unsupported media types must be refused")
	}
	q := `antenna (handbook) AND "yagi"`
	want := `(antenna handbook AND yagi) AND mediatype:audio AND collection:dlarc AND licenseurl:* AND -access-restricted-item:true AND -collection:(`
	f.search[""] = "[]"
	if _, _, err := p.Search(ctx, f, SearchQuery{Text: q, MediaType: "audio", Collection: "dlarc"}); err != nil {
		t.Fatal(err)
	}
	got := lastQuery(t, f)
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "inlibrary") {
		t.Errorf("query\n%s\nwant prefix\n%s", got, want)
	}
	if _, _, err := p.Search(ctx, f, SearchQuery{Text: "qsl", IncludeUnlicensed: true}); err != nil {
		t.Fatal(err)
	}
	if got := lastQuery(t, f); strings.Contains(got, "licenseurl") || !strings.Contains(got, "mediatype:(texts OR audio OR image)") {
		t.Errorf("unlicensed search: %s", got)
	}

	// Results drop lent, restricted and unlicensed items even if the archive returns them.
	f.search = nil
	f2 := &iaFetcher{search: map[string]string{}}
	hits, _, err := p.Search(ctx, &queryAnswer{f2, `[
		{"identifier":"good","title":"Good","mediatype":"texts","collection":["dlarc"],"licenseurl":"http://creativecommons.org/publicdomain/mark/1.0/","item_size":1000},
		{"identifier":"lent","mediatype":"texts","collection":["inlibrary"],"licenseurl":"x"},
		{"identifier":"locked","mediatype":"texts","access-restricted-item":"true","licenseurl":"x"},
		{"identifier":"bare","mediatype":"texts"},
		{"identifier":"film","mediatype":"movies","licenseurl":"x"}]`}, SearchQuery{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Identifier != "good" || !hits[0].InDLARC || hits[0].SizeEstimate != 60 || hits[0].ResourceID != "ia.item-good" {
		t.Errorf("hits %+v", hits)
	}
}

func lastQuery(t *testing.T, f *iaFetcher) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no request")
	}
	u := f.calls[len(f.calls)-1]
	i := strings.Index(u, "q=")
	if i < 0 {
		t.Fatalf("no query in %s", u)
	}
	v := u[i+2:]
	if j := strings.IndexByte(v, '&'); j >= 0 {
		v = v[:j]
	}
	s, err := urlUnescape(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// queryAnswer answers every search with the same documents.
type queryAnswer struct {
	*iaFetcher
	docs string
}

func (q *queryAnswer) Get(ctx context.Context, raw string, max int64) ([]byte, error) {
	if strings.Contains(raw, "/advancedsearch.php") {
		return []byte(`{"response":{"numFound":5,"docs":` + q.docs + `}}`), nil
	}
	return q.iaFetcher.Get(ctx, raw, max)
}

func urlUnescape(s string) (string, error) { return url.QueryUnescape(s) }
