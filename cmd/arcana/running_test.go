package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/KK4ODA/arcana/internal/fsutil"
	"github.com/KK4ODA/arcana/internal/library"
)

func TestRunningServerFindsSameLibrary(t *testing.T) {
	root := t.TempDir()
	id, err := library.Init(root, "Field kit")
	if err != nil {
		t.Fatal(err)
	}
	if libraryInUse(root) {
		t.Fatal("free library reported in use")
	}
	lk, err := fsutil.TryLock(library.Layout{Root: root}.LockFile())
	if err != nil {
		t.Fatal(err)
	}
	defer lk.Release()
	if !libraryInUse(root) {
		t.Fatal("locked library reported free")
	}

	for _, c := range []struct {
		name string
		body string
		want bool
	}{
		{"same library", fmt.Sprintf(`{"version":"0.15.3","readOnly":false,"libraryId":%q,"libraryLabel":"Field kit"}`, id.LibraryID), true},
		{"older version, same label", `{"version":"0.15.2","readOnly":false,"libraryLabel":"Field kit"}`, true},
		{"another library", `{"version":"0.15.3","readOnly":false,"libraryId":"other","libraryLabel":"Field kit"}`, false},
		{"read-only copy", fmt.Sprintf(`{"version":"0.15.3","readOnly":true,"libraryId":%q}`, id.LibraryID), false},
		{"not Arcana", `{"hello":"world"}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/session" {
					http.NotFound(w, r)
					return
				}
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
			port, _ := strconv.Atoi(p)
			// Start three ports below, as a second server would be found.
			got := runningServer(context.Background(), root, port-3)
			if (got != "") != c.want {
				t.Fatalf("got %q, want found=%v", got, c.want)
			}
			if c.want && got != fmt.Sprintf("http://127.0.0.1:%d/", port) {
				t.Fatalf("address %q", got)
			}
		})
	}
}
