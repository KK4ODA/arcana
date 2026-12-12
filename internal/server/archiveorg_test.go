package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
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
