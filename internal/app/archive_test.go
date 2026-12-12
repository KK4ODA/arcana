package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KK4ODA/arcana/internal/catalog"
	"github.com/KK4ODA/arcana/internal/library"
)

// archiveFake answers archive.org metadata requests for one audio item.
type archiveFake struct{}

func (archiveFake) Get(_ context.Context, u string, _ int64) ([]byte, error) {
	if strings.HasSuffix(u, "/metadata/qso-today-ep1") {
		return []byte(`{"metadata":{"mediatype":"audio","title":"QSO Today episode 1","date":"2016-01-01","collection":["dlarc","qso-today-podcast"],
			"licenseurl":"https://creativecommons.org/licenses/by-nc-nd/4.0/"},
			"files":[{"name":"ep1.mp3","format":"VBR MP3","size":"1234","sha1":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}`), nil
	}
	return nil, fmt.Errorf("GET %s: 404 Not Found", u)
}

func openArchiveApp(t *testing.T) *App {
	a := openTestApp(t)
	a.Fetcher = archiveFake{}
	a.archiveOrg.BaseURL = "https://ia.test"
	return a
}

func TestArchiveAddItem(t *testing.T) {
	a := openArchiveApp(t)
	ctx := context.Background()
	if _, _, err := a.ArchiveAdd(ctx, "https://example.com/details/qso-today-ep1", false); err == nil {
		t.Fatal("added a link that is not archive.org")
	}
	if _, _, err := a.ArchiveAdd(ctx, "missing-item", false); err == nil {
		t.Fatal("added an item the archive does not have")
	}
	r, status, err := a.ArchiveAdd(ctx, "https://archive.org/details/qso-today-ep1", false)
	if err != nil {
		t.Fatal(err)
	}
	if status != "added" || r.ID != "ia.item-qso-today-ep1" || r.Format != "audio" || !r.License.NoDerivatives {
		t.Fatalf("%s %+v", status, r)
	}
	// Adding again changes nothing.
	if _, _, err := a.ArchiveAdd(ctx, "qso-today-ep1", false); err != nil {
		t.Fatal(err)
	}
	if items := a.Lib.Settings.Get().Catalog.ArchiveItems; len(items) != 1 || items[0] != "qso-today-ep1" {
		t.Fatalf("settings: %v", items)
	}
	got, err := a.Store.GetResource(ctx, r.ID)
	if err != nil || got.Title != "QSO Today episode 1" {
		t.Fatalf("catalog: %+v %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(a.Lib.CatalogCache(), "ia.json"))
	if err != nil || !strings.Contains(string(data), "ia.item-qso-today-ep1") {
		t.Fatalf("the item must be kept in the catalog cache: %v", err)
	}

	// Turned off, nothing can be searched or added.
	if _, err := a.Lib.Settings.Update(func(s *library.Settings) error { s.Catalog.InternetArchiveEnabled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.ArchiveAdd(ctx, "qso-today-ep1", false); err != ErrArchiveOff {
		t.Fatalf("err %v", err)
	}
	if _, _, err := a.ArchiveSearch(ctx, catalog.SearchQuery{Text: "x"}); err != ErrArchiveOff {
		t.Fatalf("err %v", err)
	}
}

func TestArchiveSuggestions(t *testing.T) {
	a := openArchiveApp(t)
	ctx := context.Background()
	if _, err := a.ArchiveSuggest("not a link at all", "", "ext"); err == nil {
		t.Fatal("accepted a suggestion that names no item")
	}
	sg, err := a.ArchiveSuggest("https://archive.org/details/qso-today-ep1", "QSO Today\x00 1", "Add to Arcana")
	if err != nil {
		t.Fatal(err)
	}
	if sg.Identifier != "qso-today-ep1" || sg.Title != "QSO Today 1" || sg.From != "Add to Arcana" {
		t.Fatalf("%+v", sg)
	}
	again, _ := a.ArchiveSuggest("qso-today-ep1", "", "other")
	if again.ID != sg.ID || len(a.ArchiveSuggestions()) != 1 {
		t.Fatal("the same item must be suggested once")
	}
	// Nothing reaches the catalog until the operator accepts.
	if _, err := a.Store.GetResource(ctx, "ia.item-qso-today-ep1"); err == nil {
		t.Fatal("a suggestion added the item")
	}
	if _, err := a.ArchiveResolveSuggestion(ctx, "nope", true); err == nil {
		t.Fatal("resolved an unknown suggestion")
	}
	if st, err := a.ArchiveResolveSuggestion(ctx, sg.ID, false); err != nil || st != "dismissed" || len(a.ArchiveSuggestions()) != 0 {
		t.Fatalf("dismiss: %s %v", st, err)
	}
}
