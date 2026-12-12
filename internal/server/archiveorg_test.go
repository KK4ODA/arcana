package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KK4ODA/arcana/internal/catalog"
	"github.com/KK4ODA/arcana/internal/content"
	"github.com/KK4ODA/arcana/internal/integration"
)

// publishTestFiles installs res with the given file contents.
func publishTestFiles(t *testing.T, e *env, res catalog.Resource, files map[string]string) {
	t.Helper()
	var staged []content.StagedFile
	for _, f := range res.Files {
		data := []byte(files[f.Name])
		sp := filepath.Join(e.app.Lib.Layout.Staging(), "job-"+res.ID, f.Name+".part")
		if err := os.MkdirAll(filepath.Dir(sp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sp, data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		staged = append(staged, content.StagedFile{Path: sp, Name: f.Name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
	}
	if _, err := e.app.Content.Publish(context.Background(), res, staged, "test", false); err != nil {
		t.Fatal(err)
	}
}

// An Internet Archive pack lists its documents with their titles, and a
// no-derivatives license keeps the integration API from making excerpts
// while the whole text stays available.
func TestArchivePackPartsAndNoDerivatives(t *testing.T) {
	e := newEnv(t)
	mirror := []catalog.Mirror{{URL: "https://archive.org/download/x/x.pdf"}}
	pack := catalog.Resource{ID: "ia.dlarc-test", Provider: "ia", Title: "Test pack", Version: "2026-12-01", Format: "pdf",
		Category: catalog.CategoryRadio,
		Files:    []catalog.File{{Name: "item-1.pdf", Title: "Issue 1", Mirrors: mirror}, {Name: "item-2.pdf", Title: "Issue 2", Mirrors: mirror}}}
	publishTestFiles(t, e, pack, map[string]string{"item-1.pdf": "%PDF-1.4 one", "item-2.pdf": "%PDF-1.4 two"})

	nd := catalog.Resource{ID: "ia.nd-test", Provider: "ia", Title: "Club newsletter", Version: "1", Format: "text",
		Category: catalog.CategoryRadio, License: catalog.ArchiveLicense("https://creativecommons.org/licenses/by-nc-nd/4.0/", ""),
		Files: []catalog.File{{Name: "news.txt", Mirrors: mirror}}}
	publishTestFiles(t, e, nd, map[string]string{"news.txt": "Field day results: forty stations on the air."})
	if _, err := e.app.ReindexDocuments(context.Background()); err != nil {
		t.Fatal(err)
	}

	rec := e.do(e.appH, "GET", "/api/library", local, "127.0.0.1:18470", nil, nil)
	var lib struct {
		Resources []installedView `json:"resources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &lib); err != nil {
		t.Fatal(err)
	}
	for _, r := range lib.Resources {
		switch r.ResourceID {
		case pack.ID:
			if len(r.Parts) != 2 || r.Parts[0].Title != "Issue 1" || r.Parts[1].Name != "item-2.pdf" {
				t.Errorf("parts %+v", r.Parts)
			}
		case nd.ID:
			if len(r.Parts) != 0 || !r.License.NoDerivatives || r.License.Redistribution != catalog.RedistNonCommercial {
				t.Errorf("nd resource %+v", r)
			}
		}
	}

	_, tok, err := e.app.Integrations.Create("Reader", []string{integration.ScopeDocs})
	if err != nil {
		t.Fatal(err)
	}
	auth := map[string]string{"Authorization": "Bearer " + tok}
	rec = e.do(e.appH, "GET", "/api/integration/v1/documents/ia.nd-test/excerpt?path=news.txt", lanClient, "127.0.0.1:18470", auth, nil)
	if rec.Code != 403 {
		t.Fatalf("excerpt of a no-derivatives resource: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.do(e.appH, "GET", "/api/integration/v1/documents/ia.nd-test/text?path=news.txt", lanClient, "127.0.0.1:18470", auth, nil)
	var m struct {
		Citation struct {
			License struct {
				NoDerivatives bool `json:"noDerivatives"`
			} `json:"license"`
		} `json:"citation"`
	}
	json.Unmarshal(rec.Body.Bytes(), &m)
	if rec.Code != 200 || !m.Citation.License.NoDerivatives {
		t.Fatalf("text: %d %s", rec.Code, rec.Body.String())
	}
}

// Recordings list each file with its date so the player and the library can
// show them, even when there is only one.
func TestArchiveAudioParts(t *testing.T) {
	e := newEnv(t)
	mirror := []catalog.Mirror{{URL: "https://archive.org/download/x/x.mp3"}}
	res := catalog.Resource{ID: "ia.item-twiar-1", Provider: "ia", Title: "TWIAR 1", Version: "1", Format: "audio",
		Category: catalog.CategoryRadio, Files: []catalog.File{{Name: "twiar-1.mp3", Title: "TWIAR 1", Date: "2019-06-01", Mirrors: mirror}}}
	publishTestFiles(t, e, res, map[string]string{"twiar-1.mp3": "ID3 not really audio"})
	rec := e.do(e.appH, "GET", "/api/library", local, "127.0.0.1:18470", nil, nil)
	var lib struct {
		Resources []installedView `json:"resources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &lib); err != nil {
		t.Fatal(err)
	}
	if len(lib.Resources) != 1 || len(lib.Resources[0].Parts) != 1 || lib.Resources[0].Parts[0].Date != "2019-06-01" || lib.Resources[0].OpenPath == "" {
		t.Fatalf("%+v", lib.Resources)
	}
}

// The browser extension suggests items with a library:queue token, from
// its own origin; web pages on other sites cannot.
func TestArchiveSuggestFromExtension(t *testing.T) {
	e := newEnv(t)
	_, other, err := e.app.Integrations.Create("Reader", []string{integration.ScopeDocs})
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := e.app.Integrations.Create("Add to Arcana", []string{integration.ScopeQueue})
	if err != nil {
		t.Fatal(err)
	}
	body := func() *strings.Reader {
		return strings.NewReader(`{"ref":"https://archive.org/details/qso-today-ep1","title":"QSO Today 1"}`)
	}
	ext := map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json",
		"Origin": "chrome-extension://abcdefghijklmnop", "Sec-Fetch-Site": "cross-site"}
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"wrong scope", map[string]string{"Authorization": "Bearer " + other, "Content-Type": "application/json"}, 403},
		{"web page on another site", map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json",
			"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, 403},
		{"extension", ext, 202},
	}
	for _, c := range cases {
		rec := e.do(e.appH, "POST", "/api/integration/v1/library/suggest", lanClient, "127.0.0.1:18470", c.hdr, body())
		if rec.Code != c.want {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}
	rec := e.do(e.appH, "POST", "/api/integration/v1/library/suggest", lanClient, "127.0.0.1:18470", ext, strings.NewReader(`{"ref":"https://example.com/x"}`))
	if rec.Code != 400 {
		t.Errorf("a link that is not archive.org: %d", rec.Code)
	}
	if sg := e.app.ArchiveSuggestions(); len(sg) != 1 || sg[0].Identifier != "qso-today-ep1" || sg[0].From != "Add to Arcana" {
		t.Fatalf("suggestions %+v", sg)
	}
	// The extension's origin is allowed on the integration API only.
	if extensionIntegrationCall(httptest.NewRequest("POST", "/api/integration/v1/library/suggest", nil)) {
		t.Error("a call with no origin is not an extension call")
	}
	r := httptest.NewRequest("PUT", "/api/settings", nil)
	r.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	if extensionIntegrationCall(r) {
		t.Error("an extension may only reach the integration API")
	}
}
