package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KK4ODA/arcana/internal/catalog"
	"github.com/KK4ODA/arcana/internal/fsutil"
	"github.com/KK4ODA/arcana/internal/library"
)

// ArchiveHit is a search result with where the item stands in this library.
type ArchiveHit struct {
	catalog.SearchHit
	// Status is "installed", "added" (in the catalog) or "".
	Status string `json:"status"`
}

// ErrArchiveOff is returned when the Internet Archive catalog is turned off.
var ErrArchiveOff = errors.New("the Internet Archive catalog is turned off; turn it on in Settings → Catalog sources")

// ArchiveSearch searches archive.org for items that can be added (ADR-0031).
func (a *App) ArchiveSearch(ctx context.Context, q catalog.SearchQuery) ([]ArchiveHit, int, error) {
	if !a.Lib.Settings.Get().Catalog.InternetArchiveEnabled {
		return nil, 0, ErrArchiveOff
	}
	hits, total, err := a.archiveOrg.Search(ctx, a.Fetcher, q)
	if err != nil {
		return nil, 0, err
	}
	out := make([]ArchiveHit, 0, len(hits))
	for _, h := range hits {
		st := ""
		if _, err := a.Store.GetInstalled(ctx, h.ResourceID); err == nil {
			st = "installed"
		} else if _, err := a.Store.GetResource(ctx, h.ResourceID); err == nil {
			st = "added"
		}
		out = append(out, ArchiveHit{SearchHit: h, Status: st})
	}
	return out, total, nil
}

// ArchiveAdd adds one archive.org item, named by link or identifier, to the
// catalog and optionally queues its download. The item is checked against
// the archive first: lending, restricted and unopenable items are refused.
func (a *App) ArchiveAdd(ctx context.Context, ref string, download bool) (catalog.Resource, string, error) {
	if a.Lib.ReadOnly {
		return catalog.Resource{}, "", library.ErrReadOnly
	}
	if !a.Lib.Settings.Get().Catalog.InternetArchiveEnabled {
		return catalog.Resource{}, "", ErrArchiveOff
	}
	id, err := catalog.ParseItemRef(ref)
	if err != nil {
		return catalog.Resource{}, "", err
	}
	r, err := a.archiveOrg.ItemResource(ctx, a.Fetcher, id)
	if err != nil {
		return catalog.Resource{}, "", err
	}
	valid, errs := catalog.ValidateAll(a.archiveOrg.ID(), []catalog.Resource{r})
	if len(errs) > 0 {
		return catalog.Resource{}, "", errs[0]
	}
	r = valid[0]
	if _, err := a.Lib.Settings.Update(func(s *library.Settings) error {
		for _, have := range s.Catalog.ArchiveItems {
			if have == id {
				return nil
			}
		}
		if len(s.Catalog.ArchiveItems) >= 500 {
			return errors.New("500 Internet Archive items are already added; remove some first")
		}
		s.Catalog.ArchiveItems = append(slices.Clone(s.Catalog.ArchiveItems), id)
		return nil
	}); err != nil {
		return catalog.Resource{}, "", err
	}
	if err := a.Store.UpsertResources(ctx, []catalog.Resource{r}); err != nil {
		return catalog.Resource{}, "", err
	}
	a.saveArchiveCache(r)
	status := "added"
	if download {
		status = a.EnqueueByID(ctx, []string{r.ID})[r.ID]
	}
	return r, status, nil
}

// saveArchiveCache puts r into the provider's catalog cache, so the item is
// still in the catalog after a restart without going online. The cache's
// fetch time is kept, so the index is not reloaded needlessly.
func (a *App) saveArchiveCache(r catalog.Resource) {
	p := filepath.Join(a.Lib.CatalogCache(), a.archiveOrg.ID()+".json")
	c := catalogCache{Format: "arcana-catalog-cache", Provider: a.archiveOrg.ID(), Name: a.archiveOrg.Name(), FetchedAt: time.Now().UTC().Truncate(time.Second)}
	if data, err := os.ReadFile(p); err == nil {
		var old catalogCache
		if json.Unmarshal(data, &old) == nil && old.Format == c.Format && old.Provider == c.Provider {
			c = old
		}
	} else if ps, err := a.Store.Providers(context.Background()); err == nil {
		// No cache yet: keep the index's record so it matches.
		for _, pr := range ps {
			if pr.ID == c.Provider {
				if t, err := time.Parse(time.RFC3339, pr.FetchedAt); err == nil {
					c.FetchedAt = t
				}
			}
		}
	}
	replaced := false
	for i := range c.Resources {
		if c.Resources[i].ID == r.ID {
			c.Resources[i], replaced = r, true
		}
	}
	if !replaced {
		c.Resources = append(c.Resources, r)
	}
	data, err := json.Marshal(c)
	if err == nil {
		err = fsutil.WriteFileAtomic(p, data, 0o644)
	}
	if err != nil {
		a.Log.Warn("save catalog cache", "err", fmt.Errorf("internet archive item: %w", err))
	}
}

// ArchiveSuggest records an item a paired program suggests (scope
// library:queue). Nothing is fetched or added until the operator accepts;
// the link is only checked to name an archive.org item.
func (a *App) ArchiveSuggest(ref, title, from string) (library.ArchiveSuggestion, error) {
	if a.Lib.ReadOnly {
		return library.ArchiveSuggestion{}, library.ErrReadOnly
	}
	id, err := catalog.ParseItemRef(ref)
	if err != nil {
		return library.ArchiveSuggestion{}, err
	}
	b := make([]byte, 6)
	rand.Read(b)
	sg := library.ArchiveSuggestion{ID: hex.EncodeToString(b), Identifier: id, Title: trimText(title, 200), From: trimText(from, 80),
		At: time.Now().UTC().Truncate(time.Second)}
	_, err = a.Lib.Settings.Update(func(s *library.Settings) error {
		for _, have := range s.Catalog.ArchiveSuggestions {
			if have.Identifier == id {
				sg = have
				return nil
			}
		}
		if len(s.Catalog.ArchiveSuggestions) >= 100 {
			return errors.New("100 suggestions are waiting; accept or dismiss some in Arcana first")
		}
		s.Catalog.ArchiveSuggestions = append(slices.Clone(s.Catalog.ArchiveSuggestions), sg)
		return nil
	})
	return sg, err
}

// ArchiveSuggestions lists suggestions waiting for the operator.
func (a *App) ArchiveSuggestions() []library.ArchiveSuggestion {
	out := a.Lib.Settings.Get().Catalog.ArchiveSuggestions
	if out == nil {
		out = []library.ArchiveSuggestion{}
	}
	return out
}

// ArchiveResolveSuggestion accepts (adds and downloads) or dismisses a
// suggestion.
func (a *App) ArchiveResolveSuggestion(ctx context.Context, id string, accept bool) (string, error) {
	var sg *library.ArchiveSuggestion
	for _, s := range a.ArchiveSuggestions() {
		if s.ID == id {
			s := s
			sg = &s
		}
	}
	if sg == nil {
		return "", catalog.ErrNotFound
	}
	status := "dismissed"
	if accept {
		_, st, err := a.ArchiveAdd(ctx, sg.Identifier, true)
		if err != nil {
			return "", err
		}
		status = st
	}
	_, err := a.Lib.Settings.Update(func(s *library.Settings) error {
		var kept []library.ArchiveSuggestion
		for _, x := range s.Catalog.ArchiveSuggestions {
			if x.ID != id {
				kept = append(kept, x)
			}
		}
		s.Catalog.ArchiveSuggestions = kept
		return nil
	})
	return status, err
}

func trimText(s string, max int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == ' ' }), " ")
	if len(s) > max {
		s = s[:max]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}
