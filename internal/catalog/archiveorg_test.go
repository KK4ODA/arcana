package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// iaFetcher answers archive.org search and metadata requests from maps
// keyed by the search query and the item identifier.
type iaFetcher struct {
	search   map[string]string // query -> docs JSON array
	metadata map[string]string // identifier -> metadata JSON
	down     map[string]bool   // identifier -> answer 503

	mu    sync.Mutex // Resolve fetches metadata concurrently
	calls []string
}

func (f *iaFetcher) Get(_ context.Context, raw string, max int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, raw)
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	switch {
	case u.Path == "/advancedsearch.php":
		docs, ok := f.search[u.Query().Get("q")]
		if !ok {
			docs = "[]"
		}
		return []byte(`{"responseHeader":{"status":0},"response":{"numFound":1,"start":0,"docs":` + docs + `}}`), nil
	case strings.HasPrefix(u.Path, "/metadata/"):
		id := strings.TrimPrefix(u.Path, "/metadata/")
		if m, ok := f.metadata[id]; ok {
			return []byte(m), nil
		}
		if f.down[id] {
			return nil, fmt.Errorf("GET %s: 503 Service Unavailable", raw)
		}
	}
	return nil, fmt.Errorf("GET %s: 404 Not Found", raw)
}

const neetsQuery = "collection:dlarc AND identifier:NEETSModule*"

func neetsFetcher() *iaFetcher {
	return &iaFetcher{
		search: map[string]string{neetsQuery: `[
			{"identifier":"NEETSModule02","title":"NEETS Module 02 Introduction to Alternating Current","mediatype":"texts","collection":["folkscanomy","dlarc"],"publicdate":"2013-05-12T03:50:00Z","item_size":120000000},
			{"identifier":"NEETSModule01","title":["NEETS Module 01 Introduction to Matter"],"mediatype":"texts","collection":["dlarc"],"publicdate":"2013-05-12T03:49:54Z","item_size":"100000000"},
			{"identifier":"NEETSModule05","title":"Lent copy","mediatype":"texts","collection":["dlarc","inlibrary"],"publicdate":"2020-01-01T00:00:00Z","item_size":5},
			{"identifier":"NEETSModule06","title":"Restricted","mediatype":"texts","collection":["dlarc"],"access-restricted-item":"true","publicdate":"2021-01-01T00:00:00Z","item_size":5},
			{"identifier":"NEETSAudio","title":"Audio","mediatype":"audio","collection":["dlarc"],"publicdate":"2022-01-01T00:00:00Z","item_size":5},
			{"identifier":"../etc","title":"Bad","mediatype":"texts","collection":["dlarc"]},
			{"identifier":"NEETSModule07","title":"Dark","mediatype":"texts","collection":["dlarc"],"publicdate":"2013-05-12T03:51:00Z","item_size":10},
			{"identifier":"NEETSModule08","title":"EPUB only","mediatype":"texts","collection":["dlarc"],"publicdate":"2013-05-12T03:52:00Z","item_size":10}
		]`},
		metadata: map[string]string{
			"NEETSModule01": `{"metadata":{"identifier":"NEETSModule01","collection":["dlarc"],"licenseurl":"http://creativecommons.org/publicdomain/mark/1.0/"},
				"files":[{"name":"NEETSModule01_jp2.zip","source":"derivative","format":"Single Page Processed JP2 ZIP","size":"95056605","sha1":"1111111111111111111111111111111111111111"},
				{"name":"NEETSModule01.pdf","source":"original","format":"Text PDF","size":"2080137","sha1":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
				{"name":"NEETSModule01.epub","source":"derivative","format":"EPUB","size":"2414938","sha1":"2222222222222222222222222222222222222222"}]}`,
			"NEETSModule02": `{"metadata":{"collection":"dlarc"},"files":[
				{"name":"Module 02/NEETS #2.pdf","source":"original","format":"Text PDF","size":"3000","sha1":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","private":"true"},
				{"name":"Module 02/NEETS #2 alt.pdf","source":"derivative","format":"Additional Text PDF","size":"4000","sha1":"cccccccccccccccccccccccccccccccccccccccc"}]}`,
			"NEETSModule07": `{"is_dark":true,"metadata":{},"files":[{"name":"x.pdf","format":"Text PDF","size":"1","sha1":"dddddddddddddddddddddddddddddddddddddddd"}]}`,
			"NEETSModule08": `{"metadata":{"collection":["dlarc"]},"files":[
				{"name":"m8.pdf","format":"Text PDF","size":"10"},
				{"name":"m8.epub","format":"EPUB","size":"20","sha1":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}]}`,
		},
	}
}

func TestArchiveOrgRulesAreReviewed(t *testing.T) {
	p := &ArchiveOrgProvider{}
	rules, err := p.loadRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules.Packs) < 4 {
		t.Fatalf("%d packs", len(rules.Packs))
	}
	for _, b := range []string{"inlibrary", "printdisabled", "dlarc-library", "pub_qst"} {
		if !rules.blocked([]string{b}) {
			t.Errorf("collection %s is not blocked", b)
		}
	}
	seen := map[string]bool{}
	ids := map[string]bool{}
	for _, pk := range rules.Packs {
		if ids[pk.ID] || !idRe.MatchString("ia."+pk.ID) || pk.Query == "" {
			t.Errorf("pack %q: duplicate, bad id or no query", pk.ID)
		}
		ids[pk.ID] = true
		// Only packs with a reviewed license may appear in collections.
		seen[pk.ID] = pk.LicenseFrom == "" && pk.SplitBy == ""
		switch pk.LicenseFrom {
		case "":
			if !pk.License.Verified || pk.License.Notes == "" || !strings.Contains(pk.License.Notes, "Reviewed") {
				t.Errorf("pack %s: a pack's license must be reviewed and say so", pk.ID)
			}
		case "items":
			if pk.License.ID != "" {
				t.Errorf("pack %s: takes its license from the items but also names one", pk.ID)
			}
		default:
			t.Errorf("pack %s: licenseFrom %q", pk.ID, pk.LicenseFrom)
		}
		if archiveFormats[pk.mediaType()] == "" || (pk.SplitBy != "" && pk.SplitBy != "decade") {
			t.Errorf("pack %s: media type %q, split %q", pk.ID, pk.MediaType, pk.SplitBy)
		}
		if !IsCategory(pk.Category) || pk.Title == "" || pk.Description == "" {
			t.Errorf("pack %s: category %q, title or description missing", pk.ID, pk.Category)
		}
	}
	presets, _ := BundledPresets()
	for _, ps := range presets {
		for _, it := range ps.Items {
			if strings.HasPrefix(it.Family, "ia.") && !seen[strings.TrimPrefix(it.Family, "ia.")] {
				t.Errorf("preset %s names %s, which is not a reviewed, unsplit pack", ps.ID, it.Family)
			}
		}
	}
}

func TestArchiveOrgFetchBuildsReviewedPacks(t *testing.T) {
	f := neetsFetcher()
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test", Now: fixedNow}
	res, err := p.Fetch(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	// Only the NEETS query returns items; empty packs are left out.
	if len(res) != 1 {
		t.Fatalf("%d resources, want 1", len(res))
	}
	valid, errs := ValidateAll(p.ID(), res)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	r := valid[0]
	if r.ID != "ia.dlarc-neets" || r.Family != r.ID || r.Format != "pdf" || r.Category != CategoryRadio {
		t.Errorf("id %s family %s format %s category %s", r.ID, r.Family, r.Format, r.Category)
	}
	if r.License.Redistribution != RedistPermitted || !r.License.Verified {
		t.Errorf("license %+v", r.License)
	}
	// Restricted, lent, audio and malformed results are dropped: four usable
	// items remain (01, 02, 07, 08); 07 is dark, which only metadata shows.
	if r.Stats["items"] != 4 {
		t.Errorf("items %d, want 4", r.Stats["items"])
	}
	// Items of 10 bytes estimate to 0.
	want := int64(100000000*archiveSizeFactor["texts"]) + int64(120000000*archiveSizeFactor["texts"])
	if !r.SizeEstimated || r.DownloadSize != want {
		t.Errorf("size %d estimated %v, want %d", r.DownloadSize, r.SizeEstimated, want)
	}
	// The newest usable item's publication date is the version, so new
	// items in the pack are offered as an update.
	if r.Version != "2013-05-12" || r.LastVerified == nil {
		t.Errorf("version %s", r.Version)
	}
	if !strings.Contains(f.calls[0], "rows=40") || !strings.Contains(f.calls[0], "output=json") {
		t.Errorf("search %s", f.calls[0])
	}
}

func TestArchiveOrgResolvePicksOneReadableFilePerItem(t *testing.T) {
	f := neetsFetcher()
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test", Now: fixedNow}
	res, err := p.Fetch(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Resolve(context.Background(), f, res[0])
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != res[0].ID || got.Version != res[0].Version {
		t.Fatal("resolve changed the resource identity")
	}
	if len(got.Files) != 3 {
		t.Fatalf("files %+v", got.Files)
	}
	f1, f2, f8 := got.Files[0], got.Files[1], got.Files[2]
	// Text PDF beats the EPUB and the page images; hashes are lower case.
	if f1.Name != "NEETSModule01.pdf" || f1.Size != 2080137 || f1.Hashes["sha1"] != strings.Repeat("a", 40) ||
		f1.Mirrors[0].URL != "https://ia.test/download/NEETSModule01/NEETSModule01.pdf" || f1.Title != "NEETS Module 01 Introduction to Matter" {
		t.Errorf("file 1 %+v", f1)
	}
	// A private file is skipped; the next format is used and its path is
	// escaped segment by segment.
	if f2.Name != "NEETSModule02.pdf" || f2.Size != 4000 ||
		f2.Mirrors[0].URL != "https://ia.test/download/NEETSModule02/Module%2002/NEETS%20%232%20alt.pdf" {
		t.Errorf("file 2 %+v", f2)
	}
	// A PDF without a published hash is skipped for the EPUB that has one.
	if f8.Name != "NEETSModule08.epub" || f8.Hashes["sha1"] != strings.Repeat("e", 40) {
		t.Errorf("file 8 %+v", f8)
	}
	if got.SizeEstimated || got.DownloadSize != 2080137+4000+20 || got.Stats["items"] != 3 {
		t.Errorf("size %d estimated %v items %d", got.DownloadSize, got.SizeEstimated, got.Stats["items"])
	}
}

func TestArchiveOrgResolveRefusesPartialPacks(t *testing.T) {
	f := neetsFetcher()
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test", Now: fixedNow, Sleep: func(time.Duration) {}}
	res, err := p.Fetch(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	delete(f.metadata, "NEETSModule02")
	f.down = map[string]bool{"NEETSModule02": true}
	if _, err := p.Resolve(context.Background(), f, res[0]); err == nil || !strings.Contains(err.Error(), "NEETSModule02") {
		t.Fatalf("err %v", err)
	}
	// Three attempts for the missing item before giving up.
	n := 0
	for _, c := range f.calls {
		if strings.HasSuffix(c, "/metadata/NEETSModule02") {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d attempts", n)
	}
	// A missing item (404) is not tried again.
	f.down = nil
	f.calls = nil
	if _, err := p.Resolve(context.Background(), f, res[0]); err == nil {
		t.Fatal("resolved a pack with a missing item")
	}
	n = 0
	for _, c := range f.calls {
		if strings.HasSuffix(c, "/metadata/NEETSModule02") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("404: %d attempts", n)
	}

	unknown := res[0]
	unknown.ProviderRef = map[string]string{"pack": "no-such-pack"}
	if _, err := p.Resolve(context.Background(), f, unknown); err == nil {
		t.Error("resolved a pack this version does not know")
	}
}

func TestArchiveLicense(t *testing.T) {
	cases := []struct {
		url, id, redist string
		nd              bool
	}{
		{"http://creativecommons.org/publicdomain/mark/1.0/", "LicenseRef-PDM-1.0", RedistUnknown, false},
		{"https://creativecommons.org/publicdomain/zero/1.0/", "CC0-1.0", RedistUnknown, false},
		{"https://creativecommons.org/licenses/by/4.0/", "CC-BY-4.0", RedistUnknown, false},
		{"http://creativecommons.org/licenses/by-sa/2.0", "CC-BY-SA-2.0", RedistUnknown, false},
		{"https://creativecommons.org/licenses/by-nc/3.0/", "CC-BY-NC-3.0", RedistNonCommercial, false},
		{"https://www.creativecommons.org/licenses/by-nc-nd/4.0/", "CC-BY-NC-ND-4.0", RedistNonCommercial, true},
		{"http://creativecommons.org/licenses/by-nd/3.0/", "CC-BY-ND-3.0", RedistUnknown, true},
		{"https://creativecommons.org/licenses/by-xx/4.0/", "LicenseRef-rights-unknown", RedistUnknown, false},
		{"", "LicenseRef-rights-unknown", RedistUnknown, false},
	}
	for _, c := range cases {
		l := ArchiveLicense(c.url, "Copyright the club")
		// Validate applies Arcana's rule: an unreviewed declaration never
		// claims "permitted".
		r := Resource{ID: "ia.x", Provider: "ia", Title: "x", Version: "1", Format: "pdf",
			Files: []File{{Name: "x.pdf", Mirrors: []Mirror{{URL: "https://archive.org/download/x/x.pdf"}}}}, License: l}
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
		if r.License.ID != c.id || r.License.Redistribution != c.redist || r.License.NoDerivatives != c.nd || r.License.Verified {
			t.Errorf("%q: got %+v", c.url, r.License)
		}
		if c.id == "LicenseRef-rights-unknown" && (!strings.Contains(l.Notes, "personal reference") || !strings.Contains(l.Notes, "Copyright the club")) {
			t.Errorf("%q: notes %q", c.url, l.Notes)
		}
	}
}

func TestArchiveJSONFieldShapes(t *testing.T) {
	for raw, want := range map[string]string{`"a"`: "a", `["b","c"]`: "b", `12`: "12", `true`: "true", `null`: "", `{}`: ""} {
		if got := jsonString(json.RawMessage(raw)); got != want {
			t.Errorf("%s: %q", raw, got)
		}
	}
	if got := jsonStrings(json.RawMessage(`"one"`)); len(got) != 1 || got[0] != "one" {
		t.Errorf("%v", got)
	}
}

// Offline, a refresh fails after one request instead of retrying every pack.
func TestArchiveOrgFetchFailsFastOffline(t *testing.T) {
	n := 0
	f := countingFetcher(func() { n++ })
	p := &ArchiveOrgProvider{BaseURL: "https://ia.test", Sleep: func(time.Duration) { t.Fatal("slept during a refresh") }}
	if _, err := p.Fetch(context.Background(), f); err == nil {
		t.Fatal("no error while offline")
	}
	if n != 1 {
		t.Errorf("%d requests", n)
	}
}

type countingFetcher func()

func (c countingFetcher) Get(_ context.Context, u string, _ int64) ([]byte, error) {
	c()
	return nil, fmt.Errorf("GET %s: dial tcp: no route to host", u)
}
