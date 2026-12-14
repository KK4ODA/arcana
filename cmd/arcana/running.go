package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/KK4ODA/arcana/internal/fsutil"
	"github.com/KK4ODA/arcana/internal/library"
)

// libraryInUse reports whether another process holds the library's write
// lock. The lock is taken and released at once when it is free.
func libraryInUse(root string) bool {
	lk, err := fsutil.TryLock(library.Layout{Root: root}.LockFile())
	if err != nil {
		return errors.Is(err, fsutil.ErrLocked)
	}
	_ = lk.Release()
	return false
}

// runningServer looks for the Arcana already serving the library at root
// on this computer, so starting Arcana a second time opens that one
// instead of a second, read-only copy (whose Discover and Downloads cannot
// change anything). Servers bind three ports from startPort upwards in
// steps of three; each candidate is asked for its session, and it must be
// the same library, writable. It returns the address to open, or "".
func runningServer(ctx context.Context, root string, startPort int) string {
	id, ok := readIdentity(root)
	if !ok {
		return ""
	}
	client := &http.Client{Timeout: 700 * time.Millisecond}
	for i := 0; i < 20; i++ {
		base := fmt.Sprintf("http://127.0.0.1:%d/", startPort+3*i)
		if sessionMatches(ctx, client, base+"api/session", id) {
			return base
		}
	}
	return ""
}

func readIdentity(root string) (library.Identity, bool) {
	var id library.Identity
	data, err := os.ReadFile(filepath.Join(root, library.MarkerFile))
	if err != nil || json.Unmarshal(data, &id) != nil {
		return id, false
	}
	return id, true
}

func sessionMatches(ctx context.Context, client *http.Client, url string, id library.Identity) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var s struct {
		Version      string `json:"version"`
		ReadOnly     bool   `json:"readOnly"`
		LibraryID    string `json:"libraryId"`
		LibraryLabel string `json:"libraryLabel"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&s) != nil || s.Version == "" || s.ReadOnly {
		return false
	}
	if s.LibraryID != "" {
		return s.LibraryID == id.LibraryID
	}
	// Arcana 0.15.2 and earlier do not report the library ID.
	return s.LibraryLabel != "" && s.LibraryLabel == id.Label
}
