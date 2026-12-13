package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KK4ODA/arcana/internal/catalog"
	"github.com/KK4ODA/arcana/internal/content"
	"github.com/KK4ODA/arcana/internal/library"
	"github.com/KK4ODA/arcana/internal/storage"
	"github.com/KK4ODA/arcana/internal/store"
)

// fixture is a library with a manager whose network policy allows the
// loopback test servers.
type fixture struct {
	t       testing.TB
	lib     library.Layout
	st      *store.Store
	content *content.Manager
	mgr     *Manager
	avail   atomic.Int64
	cancel  context.CancelFunc
	// extractors are passed to the manager.
	extractors map[string]Extractor
	// opts, when set, adjusts the manager's options.
	opts func(*Options)
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Arcana")
	if _, err := library.Init(root, "test"); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, lib: library.Layout{Root: root}}
	f.avail.Store(100 << 30)
	st, err := store.Open(f.lib.DB())
	if err != nil {
		t.Fatal(err)
	}
	f.st = st
	f.content = &content.Manager{Layout: f.lib, Store: st}
	t.Cleanup(func() {
		if f.mgr != nil {
			f.mgr.Stop()
		}
		st.Close()
	})
	return f
}

func (f *fixture) start() {
	f.t.Helper()
	settings := library.DefaultSettings()
	settings.AllowPrivateNetworkDownloads = true
	settings.ReserveBytes = 1 << 20
	o := Options{
		Store:    f.st,
		Layout:   f.lib,
		Content:  f.content,
		Settings: func() library.Settings { return settings },
		Volume: func() (storage.Volume, error) {
			return storage.Volume{TotalBytes: 200 << 30, AvailBytes: uint64(f.avail.Load()), FSType: "exfat"}, nil
		},
		CheckpointBytes:    64 << 10,
		CheckpointInterval: time.Hour,
		RetryBase:          10 * time.Millisecond,
		RetryMax:           50 * time.Millisecond,
		MaxHTTPAttempts:    4,
		StallTimeout:       2 * time.Second,
		Extractors:         f.extractors,
	}
	if f.opts != nil {
		f.opts(&o)
	}
	f.mgr = New(o)
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	if err := f.mgr.Start(ctx); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) stop() {
	f.mgr.Stop()
	f.cancel()
	f.mgr = nil
}

func (f *fixture) wait(id string, states ...string) *store.Job {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		j, err := f.st.GetJob(context.Background(), id)
		if err == nil {
			for _, s := range states {
				if j.State == s {
					return j
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := f.st.GetJob(context.Background(), id)
	f.t.Fatalf("job %s did not reach %v; state %s error %q", id, states, j.State, j.Error)
	return nil
}

func payload(n int, seed byte) []byte {
	b := make([]byte, n)
	x := uint32(seed) + 1
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func resource(id, version string, data []byte, urls ...string) catalog.Resource {
	var mirrors []catalog.Mirror
	for _, u := range urls {
		mirrors = append(mirrors, catalog.Mirror{URL: u})
	}
	return catalog.Resource{
		ID: "test." + id, Provider: "test", Title: "Test " + id, Version: version, Format: "zim",
		Languages: []string{"en"},
		Files: []catalog.File{{Name: id + "_" + version + ".zim", Size: int64(len(data)),
			Hashes: map[string]string{"sha256": sum(data)}, Mirrors: mirrors}},
	}
}

// rangeServer serves data with full Range/If-Range support and records the
// Range headers it receives.
type rangeServer struct {
	*httptest.Server
	mu     sync.Mutex
	ranges []string
	data   []byte
	etag   string
	// dropAfter closes the connection after sending this many body bytes
	// on the first request only.
	dropAfter int
	requests  atomic.Int32
}

func newRangeServer(t *testing.T, data []byte) *rangeServer {
	rs := &rangeServer{data: data, etag: `"v1"`}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := rs.requests.Add(1)
		rs.mu.Lock()
		rs.ranges = append(rs.ranges, r.Header.Get("Range"))
		etag, d, drop := rs.etag, rs.data, rs.dropAfter
		rs.mu.Unlock()
		w.Header().Set("ETag", etag)
		if n == 1 && drop > 0 {
			w.Header().Set("Content-Length", fmt.Sprint(len(d)))
			w.WriteHeader(200)
			w.Write(d[:drop])
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		http.ServeContent(w, r, "f.zim", time.Unix(0, 0), bytes.NewReader(d))
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (f *fixture) installedFile(id string) []byte {
	f.t.Helper()
	in, err := f.st.GetInstalled(context.Background(), id)
	if err != nil {
		f.t.Fatalf("not installed: %v", err)
	}
	p, err := f.content.FilePath(in, in.Files[0])
	if err != nil {
		f.t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func TestDownloadVerifyInstall(t *testing.T) {
	f := newFixture(t)
	data := payload(300<<10, 1)
	srv := newRangeServer(t, data)
	f.start()
	job, err := f.mgr.Enqueue(context.Background(), resource("a", "2026-10", data, srv.URL+"/a.zim"))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)
	if got := f.installedFile("test.a"); !bytes.Equal(got, data) {
		t.Fatal("installed content differs")
	}
	if _, err := os.Stat(filepath.Join(f.lib.Content(), "test.a", content.SidecarName)); err != nil {
		t.Fatal("sidecar missing")
	}
	if entries, _ := os.ReadDir(f.lib.Staging()); len(entries) != 0 {
		t.Fatalf("staging not cleaned: %v", entries)
	}
	if _, err := f.mgr.Enqueue(context.Background(), resource("a", "2026-10", data, srv.URL+"/a.zim")); err != ErrAlreadyInstalled {
		t.Fatalf("re-enqueue same version: %v", err)
	}
}

func TestResumeAfterConnectionDrop(t *testing.T) {
	f := newFixture(t)
	data := payload(1<<20, 2)
	srv := newRangeServer(t, data)
	srv.dropAfter = 400 << 10
	f.start()
	job, err := f.mgr.Enqueue(context.Background(), resource("b", "1", data, srv.URL+"/b.zim"))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)
	if !bytes.Equal(f.installedFile("test.b"), data) {
		t.Fatal("content differs after resume")
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.ranges) < 2 || !strings.HasPrefix(srv.ranges[1], "bytes=") || srv.ranges[1] == "bytes=0-" {
		t.Fatalf("second request should resume with a range, got %q", srv.ranges)
	}
}

// TestResumeAfterCrash constructs the state a power loss leaves behind: a
// checkpoint in the database, and a staging file with extra bytes written
// after that checkpoint. The manager must discard the extra bytes, restore
// the hash state, and request only the remainder.
func TestResumeAfterCrash(t *testing.T) {
	f := newFixture(t)
	data := payload(2<<20, 3)
	srv := newRangeServer(t, data)
	res := resource("c", "1", data, srv.URL+"/c.zim")
	if err := res.Validate(); err != nil {
		t.Fatal(err)
	}

	const checkpoint = 700 << 10
	h := sha256.New()
	h.Write(data[:checkpoint])
	state, _ := (hashSet{"sha256": h}).marshal()
	job := &store.Job{ID: "crashjob", ResourceID: res.ID, Version: res.Version, State: store.JobRunning,
		Resource: res, Resolved: true, Offset: checkpoint, HashState: state}
	if err := f.st.PutJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(f.lib.Staging(), job.ID)
	os.MkdirAll(staging, 0o755)
	garbage := append(append([]byte{}, data[:checkpoint]...), bytes.Repeat([]byte{0xEE}, 123456)...)
	os.WriteFile(filepath.Join(staging, res.Files[0].Name+".part"), garbage, 0o644)

	f.start()
	f.wait(job.ID, store.JobCompleted)
	if !bytes.Equal(f.installedFile(res.ID), data) {
		t.Fatal("content differs after crash recovery")
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.ranges[0] != fmt.Sprintf("bytes=%d-", checkpoint) {
		t.Fatalf("expected resume from checkpoint, got %q", srv.ranges)
	}
}

func TestServerWithoutRangeSupport(t *testing.T) {
	f := newFixture(t)
	data := payload(512<<10, 4)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Ignores Range entirely and drops the first connection midway.
		n := calls.Add(1)
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.WriteHeader(200)
		if n == 1 {
			w.Write(data[:200<<10])
			w.(http.Flusher).Flush()
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	f.start()
	job, err := f.mgr.Enqueue(context.Background(), resource("d", "1", data, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)
	if !bytes.Equal(f.installedFile("test.d"), data) {
		t.Fatal("content differs: partial data was not discarded when the server ignored Range")
	}
}

func TestMirrorFallback(t *testing.T) {
	f := newFixture(t)
	data := payload(100<<10, 5)
	missing := httptest.NewServer(http.NotFoundHandler())
	defer missing.Close()
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "overloaded", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	good := newRangeServer(t, data)
	f.start()
	job, err := f.mgr.Enqueue(context.Background(), resource("e", "1", data, missing.URL, failing.URL, good.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)
}

func TestCorruptDownloadNeverInstalled(t *testing.T) {
	f := newFixture(t)
	good := payload(200<<10, 6)
	bad := append([]byte{}, good...)
	bad[1000] ^= 0xFF
	srv := newRangeServer(t, bad)
	f.start()
	job, err := f.mgr.Enqueue(context.Background(), resource("f", "1", good, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(job.ID, store.JobFailed)
	if !strings.Contains(j.Error, "verification") {
		t.Fatalf("error should explain verification failure: %q", j.Error)
	}
	if _, err := f.st.GetInstalled(context.Background(), "test.f"); err == nil {
		t.Fatal("corrupted download was installed")
	}
	if _, err := os.Stat(filepath.Join(f.lib.Content(), "test.f")); err == nil {
		t.Fatal("corrupted data reached content/")
	}
}

func TestUpdateReplacesOnlyAfterVerification(t *testing.T) {
	f := newFixture(t)
	v1 := payload(150<<10, 7)
	v2 := payload(160<<10, 8)
	s1 := newRangeServer(t, v1)
	f.start()
	j1, err := f.mgr.Enqueue(context.Background(), resource("g", "2026-01", v1, s1.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(j1.ID, store.JobCompleted)

	// A corrupted v2 must leave v1 fully usable.
	corrupt := append([]byte{}, v2...)
	corrupt[5] ^= 1
	s2bad := newRangeServer(t, corrupt)
	j2, err := f.mgr.Enqueue(context.Background(), resource("g", "2026-02", v2, s2bad.URL))
	if err != nil {
		t.Fatal(err)
	}
	if j2.ReplacesVersion != "2026-01" {
		t.Fatalf("ReplacesVersion = %q", j2.ReplacesVersion)
	}
	f.wait(j2.ID, store.JobFailed)
	if !bytes.Equal(f.installedFile("test.g"), v1) {
		t.Fatal("v1 damaged by failed update")
	}

	s2 := newRangeServer(t, v2)
	j3, err := f.mgr.Enqueue(context.Background(), resource("g", "2026-02", v2, s2.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(j3.ID, store.JobCompleted)
	if !bytes.Equal(f.installedFile("test.g"), v2) {
		t.Fatal("update not installed")
	}
	if _, err := os.Stat(filepath.Join(f.lib.Content(), "test.g", "2026-01")); err == nil {
		t.Fatal("old version directory should be removed after a verified update")
	}
}

func TestInsufficientSpaceRefused(t *testing.T) {
	f := newFixture(t)
	f.avail.Store(2 << 20) // 2 MiB free, 1 MiB reserve
	data := payload(1500<<10, 9)
	f.start()
	_, err := f.mgr.Enqueue(context.Background(), resource("h", "1", data, "http://127.0.0.1:1/x"))
	if _, ok := err.(*storage.InsufficientSpaceError); !ok {
		t.Fatalf("expected InsufficientSpaceError, got %v", err)
	}
}

func TestFAT32LimitRefused(t *testing.T) {
	f := newFixture(t)
	f.start()
	f.mgr.opts.Volume = func() (storage.Volume, error) {
		return storage.Volume{TotalBytes: 64 << 30, AvailBytes: 60 << 30, FSType: "fat32"}, nil
	}
	r := resource("big", "1", []byte("x"), "http://127.0.0.1:1/x")
	r.Files[0].Size = 5 << 30
	r.DownloadSize = 5 << 30
	if _, err := f.mgr.Enqueue(context.Background(), r); err == nil || !strings.Contains(err.Error(), "FAT32") {
		t.Fatalf("expected FAT32 refusal, got %v", err)
	}
}

func TestPauseResumeCancel(t *testing.T) {
	f := newFixture(t)
	data := payload(2<<20, 10)
	srv := newRangeServer(t, data)
	f.start()
	// Throttle so the job is still running when paused.
	f.mgr.applyBandwidth(256 << 10)
	job, err := f.mgr.Enqueue(context.Background(), resource("i", "1", data, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobRunning)
	time.Sleep(300 * time.Millisecond)
	if err := f.mgr.Pause(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	paused := f.wait(job.ID, store.JobPaused)
	if paused.Offset == 0 {
		t.Fatal("pause should keep a checkpoint")
	}
	f.mgr.applyBandwidth(0)
	if err := f.mgr.Resume(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)

	// Cancel removes staging data.
	data2 := payload(2<<20, 11)
	srv2 := newRangeServer(t, data2)
	f.mgr.applyBandwidth(128 << 10)
	job2, err := f.mgr.Enqueue(context.Background(), resource("j", "1", data2, srv2.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job2.ID, store.JobRunning)
	time.Sleep(200 * time.Millisecond)
	if err := f.mgr.Cancel(context.Background(), job2.ID); err != nil {
		t.Fatal(err)
	}
	f.wait(job2.ID, store.JobCancelled)
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(f.lib.Staging(), job2.ID)); err == nil {
		t.Fatal("cancel should delete staging data")
	}
}

func TestShutdownAndRestartResumes(t *testing.T) {
	f := newFixture(t)
	data := payload(3<<20, 12)
	srv := newRangeServer(t, data)
	f.start()
	f.mgr.applyBandwidth(512 << 10)
	job, err := f.mgr.Enqueue(context.Background(), resource("k", "1", data, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobRunning)
	time.Sleep(500 * time.Millisecond)
	f.stop()
	j, _ := f.st.GetJob(context.Background(), job.ID)
	if j.State != store.JobQueued || j.Offset == 0 {
		t.Fatalf("after shutdown: state %s offset %d", j.State, j.Offset)
	}
	f.start()
	f.wait(job.ID, store.JobCompleted)
	if !bytes.Equal(f.installedFile("test.k"), data) {
		t.Fatal("content differs after restart")
	}
}

func TestPrivateAddressesBlockedByDefault(t *testing.T) {
	c := NewClient(func() bool { return false })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secret") }))
	defer srv.Close()
	t.Setenv("HTTP_PROXY", "")
	_, err := c.Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "local or private network") {
		t.Fatalf("expected block, got %v", err)
	}
}

func TestParseContentRange(t *testing.T) {
	s, total, ok := parseContentRange("bytes 100-199/1000")
	if !ok || s != 100 || total != 1000 {
		t.Fatal("parse failed")
	}
	if _, _, ok := parseContentRange("bytes */1000"); ok {
		t.Fatal("unsatisfied range should not parse as a start")
	}
}

// BenchmarkDownloadThroughput measures transfer, hashing and checkpointing
// overhead against a local server (no network limits).
func BenchmarkDownloadThroughput(b *testing.B) {
	data := payload(256<<20, 42)
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		f := newFixture(b)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "f", time.Unix(0, 0), bytes.NewReader(data))
		}))
		f.start()
		f.mgr.opts.CheckpointBytes = 16 << 20
		b.SetBytes(int64(len(data)))
		b.StartTimer()
		job, err := f.mgr.Enqueue(context.Background(), resource(fmt.Sprintf("bench%d", i), "1", data, srv.URL))
		if err != nil {
			b.Fatal(err)
		}
		for {
			j, _ := f.st.GetJob(context.Background(), job.ID)
			if j.State == store.JobCompleted {
				break
			}
			if j.State == store.JobFailed {
				b.Fatal(j.Error)
			}
			time.Sleep(20 * time.Millisecond)
		}
		b.StopTimer()
		srv.Close()
	}
}

func TestExtractorResumesAndRestarts(t *testing.T) {
	f := newFixture(t)
	data := payload(200<<10, 7)
	var calls atomic.Int32
	var log []string
	f.extractors = map[string]Extractor{"fake": func(ctx context.Context, req ExtractRequest) (int64, string, error) {
		n := calls.Add(1)
		_, statErr := os.Stat(req.Out)
		log = append(log, fmt.Sprintf("call %d partial=%v", n, statErr == nil))
		if err := req.Planned(int64(len(data))); err != nil {
			return 0, "", err
		}
		switch n {
		case 1: // network drops halfway; the partial output stays
			os.WriteFile(req.Out, data[:len(data)/2], 0o644)
			req.Progress(int64(len(data) / 2))
			return 0, "", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
		case 2: // the source changed: partial work must be discarded
			if statErr != nil {
				return 0, "", errors.New("partial output was not kept for resumption")
			}
			return 0, "", fmt.Errorf("%w: build replaced", ErrRestart)
		}
		if statErr == nil {
			return 0, "", errors.New("stale partial output survived a restart")
		}
		if err := os.WriteFile(req.Out, data, 0o644); err != nil {
			return 0, "", err
		}
		req.Progress(int64(len(data)))
		return int64(len(data)), sum(data), nil
	}}
	f.start()
	res := catalog.Resource{
		ID: "test.area", Provider: "test", Title: "Area", Version: "2026-11", Format: "pmtiles", Languages: []string{"mul"},
		Files:        []catalog.File{{Name: "area.pmtiles", Mirrors: []catalog.Mirror{{URL: "https://example.invalid/planet.pmtiles"}}}},
		DownloadSize: 999_999, SizeEstimated: true, ProviderRef: map[string]string{"method": "fake"},
	}
	job, err := f.mgr.Enqueue(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)
	if got := f.installedFile("test.area"); !bytes.Equal(got, data) {
		t.Fatal("installed data differs")
	}
	in, _ := f.st.GetInstalled(context.Background(), "test.area")
	if in.Resource.DownloadSize != int64(len(data)) || in.Resource.SizeEstimated {
		t.Fatalf("exact size not recorded: %d estimated=%v", in.Resource.DownloadSize, in.Resource.SizeEstimated)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls %d: %v", calls.Load(), log)
	}

	// A method this build does not know fails clearly.
	res.ID, res.ProviderRef = "test.other", map[string]string{"method": "teleport"}
	job, err = f.mgr.Enqueue(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(job.ID, store.JobFailed)
	if !strings.Contains(j.Error, "teleport") {
		t.Fatalf("error %q", j.Error)
	}
}

type newestResolver struct {
	version    string
	latestOnly bool
}

func (r newestResolver) Resolve(_ context.Context, _ catalog.Fetcher, res catalog.Resource) (catalog.Resource, error) {
	res.Version = r.version
	return res, nil
}

type latestOnlyResolver struct{ newestResolver }

func (r latestOnlyResolver) LatestOnly() bool { return true }

// A source that keeps only its newest version (openFDA) moves on while a
// download is queued: the job must follow it instead of restarting forever.
func TestLatestOnlySourceAdoptsNewerVersion(t *testing.T) {
	f := newFixture(t)
	data := payload(64<<10, 3)
	f.extractors = map[string]Extractor{"fake": func(ctx context.Context, req ExtractRequest) (int64, string, error) {
		if req.Resource.Version != "2026-12-11" {
			return 0, "", fmt.Errorf("%w: catalog has %s", ErrRestart, req.Resource.Version)
		}
		if err := os.WriteFile(req.Out, data, 0o644); err != nil {
			return 0, "", err
		}
		req.Progress(int64(len(data)))
		return int64(len(data)), sum(data), nil
	}}
	f.opts = func(o *Options) {
		o.Resolvers = map[string]catalog.Resolver{
			"latest": latestOnlyResolver{newestResolver{version: "2026-12-11"}},
			"pinned": newestResolver{version: "2026-12-11"},
		}
	}
	f.start()
	res := catalog.Resource{
		ID: "latest.labels", Provider: "latest", Title: "Labels", Version: "2026-11-20", Format: "druglabels", Languages: []string{"en"},
		Files:        []catalog.File{{Name: "labels.db", Mirrors: []catalog.Mirror{{URL: "https://example.invalid/download.json"}}}},
		DownloadSize: 99_999, SizeEstimated: true, ProviderRef: map[string]string{"method": "fake"},
	}
	job, err := f.mgr.Enqueue(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.ID, store.JobCompleted)
	in, err := f.st.GetInstalled(context.Background(), "latest.labels")
	if err != nil || in.Version != "2026-12-11" || in.Resource.Version != "2026-12-11" {
		t.Fatalf("installed %+v %v", in.Version, err)
	}
	if got := f.installedFile("latest.labels"); !bytes.Equal(got, data) {
		t.Fatal("installed data differs")
	}

	// Any other resolver must still return the queued version.
	res.ID, res.Provider = "pinned.labels", "pinned"
	job, err = f.mgr.Enqueue(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(job.ID, store.JobFailed); !strings.Contains(j.Error, "queued version") {
		t.Fatalf("error %q", j.Error)
	}
}

// TestMultiFileStateBetweenFiles: after the first file of a multi-file
// resource is verified, the job must read "downloading" again while the
// next file transfers, not "verifying" until the end.
func TestMultiFileStateBetweenFiles(t *testing.T) {
	f := newFixture(t)
	small := payload(16<<10, 20)
	big := payload(2<<20, 21)
	srvSmall := newRangeServer(t, small)
	srvBig := newRangeServer(t, big)
	f.start()
	res := resource("m", "1", small, srvSmall.URL)
	res.Files = append(res.Files, catalog.File{Name: "m_2.mp3", Size: int64(len(big)),
		Hashes: map[string]string{"sha256": sum(big)}, Mirrors: []catalog.Mirror{{URL: srvBig.URL}}})
	f.mgr.applyBandwidth(256 << 10)
	job, err := f.mgr.Enqueue(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := f.st.GetJob(context.Background(), job.ID)
		if err == nil && j.FileIndex == 1 && j.State == store.JobRunning {
			break
		}
		if err == nil && j.FileIndex == 1 && j.State == store.JobVerifying {
			t.Fatal("job reads verifying while downloading the second file")
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never reached the second file; state %s", j.State)
		}
		time.Sleep(5 * time.Millisecond)
	}
	views, err := f.mgr.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if views[0].State != store.JobRunning {
		t.Fatalf("listed state %q, want downloading", views[0].State)
	}
	f.mgr.applyBandwidth(0)
	f.wait(job.ID, store.JobCompleted)
}

// TestExtractorPhaseListed: a build step after the download shows as the
// job's phase, with no speed, and the phase clears when the job ends.
func TestExtractorPhaseListed(t *testing.T) {
	f := newFixture(t)
	data := payload(64<<10, 8)
	inBuild, release := make(chan struct{}), make(chan struct{})
	f.extractors = map[string]Extractor{"fake": func(ctx context.Context, req ExtractRequest) (int64, string, error) {
		if err := req.Planned(int64(len(data))); err != nil {
			return 0, "", err
		}
		req.Progress(int64(len(data)))
		req.Phase("Building the reference")
		close(inBuild)
		<-release
		req.Phase("")
		os.WriteFile(req.Out, data, 0o644)
		return int64(len(data)), sum(data), nil
	}}
	f.start()
	res := catalog.Resource{
		ID: "test.build", Provider: "test", Title: "Build", Version: "1", Format: "pmtiles", Languages: []string{"en"},
		Files:        []catalog.File{{Name: "b.db", Mirrors: []catalog.Mirror{{URL: "https://example.invalid/b"}}}},
		DownloadSize: 1000, SizeEstimated: true, ProviderRef: map[string]string{"method": "fake"},
	}
	job, err := f.mgr.Enqueue(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	<-inBuild
	views, err := f.mgr.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v := views[0]; v.Phase != "Building the reference" || v.Speed != 0 || v.BytesDone > v.BytesTotal {
		t.Fatalf("during build: phase %q speed %d %d of %d", v.Phase, v.Speed, v.BytesDone, v.BytesTotal)
	}
	close(release)
	f.wait(job.ID, store.JobCompleted)
	views, _ = f.mgr.List(context.Background())
	if views[0].Phase != "" {
		t.Fatalf("phase %q after completion", views[0].Phase)
	}
}

// TestJobStallRestarts: a transfer that stops receiving data without any
// request timing out is restarted from its checkpoint instead of sitting
// in the list forever with its last speed.
func TestJobStallRestarts(t *testing.T) {
	f := newFixture(t)
	data := payload(1<<20, 30)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.WriteHeader(200)
			w.Write(data[:300<<10])
			w.(http.Flusher).Flush()
			<-r.Context().Done() // hang until the client gives up
			return
		}
		http.ServeContent(w, r, "f.zim", time.Unix(0, 0), bytes.NewReader(data))
	}))
	defer srv.Close()
	f.opts = func(o *Options) {
		o.StallTimeout = time.Hour // the request watchdog never fires
		o.JobStallTimeout = 300 * time.Millisecond
		o.Connections = 1
	}
	f.start()
	job, err := f.mgr.Enqueue(context.Background(), resource("s", "1", data, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(job.ID, store.JobCompleted)
	if j.Attempts == 0 {
		t.Fatal("stall was not counted as a retry")
	}
	if !bytes.Equal(f.installedFile("test.s"), data) {
		t.Fatal("content differs after the stall")
	}
	if n.Load() < 2 {
		t.Fatalf("expected a second request, got %d", n.Load())
	}
}
