package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anoopknayak/berryprep/internal/image"
	"github.com/anoopknayak/berryprep/internal/system"
)

const (
	date     = "2026-12-24"
	liteName = date + "-raspios-forky-arm64-lite.img.xz"
	diskID   = 0x22d631a0
)

var lite = Editions[0]

// packed is a real partition table followed by filler that does not compress.
func packed(t *testing.T, filler int) []byte {
	t.Helper()
	content, err := os.ReadFile("../layout/testdata/raspios-2026-12-24.mbr")
	if err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewPCG(1, 2))
	for range filler {
		content = append(content, byte(random.Uint32()))
	}
	cmd := exec.Command("xz", "--compress", "--stdout", "-0")
	cmd.Stdin = bytes.NewReader(content)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sumOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func links(names ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<a href="?C=N;O=D">Name</a> <a href="/">Parent Directory</a>`)
		for _, name := range names {
			fmt.Fprintf(w, "<a href=%q>%s</a> 2026-12-24 10:00\n", name, name)
		}
	}
}

func serve(t *testing.T, mux *http.ServeMux) Catalog {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return Catalog{Base: srv.URL, Dir: filepath.Join(t.TempDir(), "new", "cache"), Runner: system.Exec{}}
}

func write(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestVersionsAreSupportedOnesNewestFirst(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/raspios_lite_arm64/images/{$}", links(
		"raspios_lite_arm64-2020-08-24/",
		"raspios_lite_arm64-2025-10-02/",
		"raspios_lite_arm64-2026-12-24/",
		"raspios_lite_arm64-"+Oldest+"/",
		"raspios_lite_arm64-2026-04-01/",
		"raspios_arm64-2026-05-05/",
	))
	got, err := serve(t, mux).Versions(t.Context(), lite)
	if want := []string{"2026-12-24", "2026-04-01", Oldest}; err != nil || !slices.Equal(got, want) {
		t.Errorf("Versions = %q, %v, want %q", got, err, want)
	}
}

// A sign-in page of a public network also answers with 200.
func TestVersionsRefusesAnotherPage(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", links("login.html"))
	if got, err := serve(t, mux).Versions(t.Context(), lite); err == nil {
		t.Errorf("Versions = %q without an error", got)
	}
}

func TestDiscoverKeepsWhatWorked(t *testing.T) {
	mux := http.NewServeMux()
	for _, series := range []string{"raspios_full_armhf", "raspios_lite_arm64"} {
		mux.HandleFunc("/"+series+"/images/{$}", links(series+"-"+date+"/"))
	}
	got, err := serve(t, mux).Discover(t.Context())
	var ids []string
	for _, l := range got {
		ids = append(ids, l.ID)
		if !slices.Equal(l.Versions, []string{date}) {
			t.Errorf("%s: versions = %q", l.ID, l.Versions)
		}
	}
	if want := []string{"lite-arm64", "full-armhf"}; !slices.Equal(ids, want) {
		t.Errorf("listings = %q, want %q", ids, want)
	}
	if err == nil {
		t.Fatal("failed editions were not reported")
	}
	for _, part := range []string{"/raspios_arm64/images/", "/raspios_lite_armhf/images/", "404"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error does not mention %s: %v", part, err)
		}
	}
}

func TestResolveFindsTheExactImage(t *testing.T) {
	content := packed(t, 1000)
	names := map[string]string{
		"lite-arm64":    liteName,
		"desktop-arm64": date + "-raspios-forky-arm64.img.xz",
		"full-arm64":    date + "-raspios-forky-arm64-full.img.xz",
	}
	mux := http.NewServeMux()
	for id := range names {
		e, _ := Find(id)
		dir := "/" + e.series + "/images/" + e.series + "-" + date + "/"
		mux.HandleFunc(dir+"{$}", links(
			names["lite-arm64"]+".sha256", names["lite-arm64"], names["full-arm64"],
			names["desktop-arm64"]+".torrent", names["desktop-arm64"],
		))
		mux.HandleFunc(dir+names[id], func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
		})
		mux.HandleFunc(dir+names[id]+".sha256", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, "%s  %s\n", sumOf(content), names[id])
		})
	}
	c := serve(t, mux)
	for id, name := range names {
		e, _ := Find(id)
		img, err := c.Resolve(t.Context(), e, date)
		if err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		url := c.Base + "/" + e.series + "/images/" + e.series + "-" + date + "/" + name
		if img.URL != url || img.Path != filepath.Join(c.Dir, name) {
			t.Errorf("%s: URL %q, path %q", id, img.URL, img.Path)
		}
		if img.Bytes != int64(len(content)) || img.SHA256 != sumOf(content) || img.Table.DiskID != diskID {
			t.Errorf("%s: %+v", id, img)
		}
	}
	if _, err := os.Stat(c.Dir); err == nil {
		t.Error("looking up an image created the cache directory")
	}
}

// As in the release of 2026-06-19.
func TestResolveImageDatedBeforeItsRelease(t *testing.T) {
	const (
		dir  = "/raspios_lite_arm64/images/raspios_lite_arm64-2026-06-19/"
		name = "2026-06-18-raspios-trixie-arm64-lite.img.xz"
	)
	content := packed(t, 1000)
	mux := http.NewServeMux()
	mux.HandleFunc(dir+"{$}", links(name, name+".sha256"))
	mux.HandleFunc(dir+name, func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
	})
	mux.HandleFunc(dir+name+".sha256", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s  %s\n", sumOf(content), name)
	})
	c := serve(t, mux)
	img, err := c.Resolve(t.Context(), lite, "2026-06-19")
	if err != nil || img.URL != c.Base+dir+name {
		t.Fatalf("Resolve = %+v, %v", img, err)
	}
	if err := c.Download(t.Context(), img, func(int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	if got := c.Cached(lite, "2026-06-19"); got == "" || got != img.Path {
		t.Errorf("Cached = %q, want %q", got, img.Path)
	}
}

func TestResolveUnknownVersion(t *testing.T) {
	_, err := serve(t, http.NewServeMux()).Resolve(t.Context(), lite, "2026-12-25")
	if err == nil || !strings.Contains(err.Error(), "--list-os") || !strings.Contains(err.Error(), "2026-12-25") {
		t.Errorf("err = %v", err)
	}
}

// waited reports when the command it ran has ended.
type waited struct{ ended chan struct{} }

func (w waited) Run(ctx context.Context, cmd system.Cmd) error {
	defer close(w.ended)
	return system.Exec{}.Run(ctx, cmd)
}

// The server sends only the first part and then waits, so Resolve can only
// succeed without the rest.
func TestResolveReadsOnlyTheStart(t *testing.T) {
	content := packed(t, 4<<20)
	const dir = "/raspios_lite_arm64/images/raspios_lite_arm64-" + date + "/"
	hungUp := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc(dir+"{$}", links(liteName))
	mux.HandleFunc(dir+liteName+".sha256", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, sumOf(content))
	})
	mux.HandleFunc(dir+liteName, func(w http.ResponseWriter, r *http.Request) {
		defer close(hungUp)
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.Write(content[:1<<20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	c := serve(t, mux)
	runner := waited{make(chan struct{})}
	c.Runner = runner

	img, err := c.Resolve(t.Context(), lite, date)
	if err != nil || img.Bytes != int64(len(content)) || img.Table.DiskID != diskID {
		t.Fatalf("Resolve = %+v, %v", img, err)
	}
	for what, ended := range map[string]chan struct{}{"request": hungUp, "xz": runner.ended} {
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Errorf("the %s is still running", what)
		}
	}
}

// download serves content and returns the image to fetch, with the Range
// header of every request.
func download(t *testing.T, content []byte, handler http.HandlerFunc) (c Catalog, img Image, ranges *[]string) {
	t.Helper()
	ranges = new([]string)
	mux := http.NewServeMux()
	mux.HandleFunc("/image", func(w http.ResponseWriter, r *http.Request) {
		*ranges = append(*ranges, r.Header.Get("Range"))
		handler(w, r)
	})
	c = serve(t, mux)
	return c, Image{
		Path:   filepath.Join(c.Dir, liteName),
		URL:    c.Base + "/image",
		Bytes:  int64(len(content)),
		SHA256: sumOf(content),
	}, ranges
}

func TestDownload(t *testing.T) {
	content := packed(t, 200_000)
	size := int64(len(content))
	full := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(size))
		w.Write(content)
	}
	ranged := func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
	}
	tests := []struct {
		name    string
		part    []byte
		handler http.HandlerFunc
		ranges  []string
		first   int64 // where progress starts
	}{
		{"new", nil, ranged, []string{""}, 0},
		{"resumed", content[:70_000], ranged, []string{"bytes=70000-"}, 70_000},
		{"server ignores the range", bytes.Repeat([]byte("x"), 70_000), full, []string{"bytes=70000-"}, 0},
		{"part is complete", content, ranged, nil, size},
		{"part is too large", append(slices.Clone(content), 'x'), ranged, []string{""}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, img, ranges := download(t, content, tt.handler)
			if tt.part != nil {
				write(t, img.Path+".part", tt.part)
			}
			var seen []int64
			err := c.Download(t.Context(), img, func(done, total int64) {
				seen = append(seen, done)
				if total != size {
					t.Errorf("total = %d, want %d", total, size)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(*ranges, tt.ranges) {
				t.Errorf("ranges = %q, want %q", *ranges, tt.ranges)
			}
			if len(seen) == 0 || seen[0] != tt.first || seen[len(seen)-1] != size || !slices.IsSorted(seen) {
				t.Errorf("progress = %d, want %d to %d", seen, tt.first, size)
			}
			if got, err := os.ReadFile(img.Path); err != nil || !bytes.Equal(got, content) {
				t.Errorf("image differs: %d bytes, %v", len(got), err)
			}
			if got, want := fileNames(t, c.Dir), []string{liteName, liteName + ".sha256"}; !slices.Equal(got, want) {
				t.Errorf("files = %q, want %q", got, want)
			}
			offline := func(context.Context, string) ([]byte, error) { return nil, errors.New("offline") }
			if got, err := image.Checksum(t.Context(), offline, img.Path); err != nil || got != img.SHA256 {
				t.Errorf("Checksum = %q, %v", got, err)
			}
			if got := c.Cached(lite, date); got != img.Path {
				t.Errorf("Cached = %q, want %q", got, img.Path)
			}
		})
	}
}

func TestCancelledDownloadCanBeResumed(t *testing.T) {
	content := packed(t, 200_000)
	first := true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var img Image
	c, img, ranges := download(t, content, func(w http.ResponseWriter, r *http.Request) {
		if !first {
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
			return
		}
		first = false
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.Write(content[:50_000])
		w.(http.Flusher).Flush()
		for r.Context().Err() == nil { // cancel once everything sent is on disk
			if info, err := os.Stat(img.Path + ".part"); err == nil && info.Size() == 50_000 {
				cancel()
				<-r.Context().Done()
			}
			time.Sleep(time.Millisecond)
		}
	})
	err := c.Download(ctx, img, func(int64, int64) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got, err := os.ReadFile(img.Path + ".part"); err != nil || !bytes.Equal(got, content[:50_000]) {
		t.Fatalf("part has %d bytes, %v", len(got), err)
	}
	if got := c.Cached(lite, date); got != "" {
		t.Errorf("Cached = %q for a partial download", got)
	}
	if got := c.CachedImages(); len(got) != 0 {
		t.Errorf("CachedImages = %q for a partial download", got)
	}

	if err := c.Download(t.Context(), img, func(int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "bytes=50000-"}; !slices.Equal(*ranges, want) {
		t.Errorf("ranges = %q, want %q", *ranges, want)
	}
	if got, err := os.ReadFile(img.Path); err != nil || !bytes.Equal(got, content) {
		t.Errorf("image differs: %d bytes, %v", len(got), err)
	}
}

func TestSecondDownloadDoesNotDisturbTheFirst(t *testing.T) {
	content := packed(t, 200_000)
	var c Catalog
	var img Image
	var second error
	c, img, _ = download(t, content, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.Write(content[:50_000])
		w.(http.Flusher).Flush()
		second = c.Download(t.Context(), img, func(int64, int64) {})
		w.Write(content[50_000:])
	})
	if err := c.Download(t.Context(), img, func(int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	if second == nil || !strings.Contains(second.Error(), "already") {
		t.Errorf("second download: err = %v", second)
	}
	if got, err := os.ReadFile(img.Path); err != nil || !bytes.Equal(got, content) {
		t.Errorf("image differs: %d bytes, %v", len(got), err)
	}

	// One that starts after the first has finished uses its result.
	if err := c.Download(t.Context(), img, func(int64, int64) {}); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(img.Path + ".part"); err == nil {
		t.Error("left an empty partial download")
	}
}

func TestWrongAnswerKeepsThePart(t *testing.T) {
	content := []byte("0123456789")
	for name, handler := range map[string]http.HandlerFunc{
		"an error":     func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "busy", http.StatusServiceUnavailable) },
		"another page": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "please sign in") },
		"another range": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Range", "bytes 2-7/10")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "234567")
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, img, _ := download(t, content, handler)
			write(t, img.Path+".part", content[:4])
			if err := c.Download(t.Context(), img, func(int64, int64) {}); err == nil || !strings.Contains(err.Error(), img.URL) {
				t.Errorf("err = %v, want it to name %s", err, img.URL)
			}
			if got, err := os.ReadFile(img.Path + ".part"); err != nil || !bytes.Equal(got, content[:4]) {
				t.Errorf("part = %q, %v", got, err)
			}
		})
	}
}

func TestDownloadNeedsSpace(t *testing.T) {
	c, img, ranges := download(t, nil, http.NotFound)
	img.Bytes = 1 << 60
	err := c.Download(t.Context(), img, func(int64, int64) {})
	if err == nil || !strings.Contains(err.Error(), c.Dir) || !strings.Contains(err.Error(), "1073741824.0 GiB") {
		t.Errorf("err = %v", err)
	}
	if len(*ranges) != 0 {
		t.Error("the download was started")
	}
}

func TestCachedMatchesTheExactEdition(t *testing.T) {
	c := Catalog{Dir: filepath.Join(t.TempDir(), "with [brackets]")}
	if got := c.CachedImages(); len(got) != 0 {
		t.Errorf("CachedImages without a directory = %q", got)
	}
	liteImage := filepath.Join(c.Dir, liteName)
	full := filepath.Join(c.Dir, date+"-raspios-forky-arm64-full.img.xz")
	for _, path := range []string{liteImage, liteImage + ".sha256", full, filepath.Join(c.Dir, date+"-raspios-forky-armhf.img.xz.part"), filepath.Join(c.Dir, "mine.img.xz")} {
		write(t, path, nil)
	}
	for _, tt := range []struct{ id, version, want string }{
		{"lite-arm64", date, liteImage},
		{"full-arm64", date, full},
		{"desktop-arm64", date, ""},
		{"desktop-armhf", date, ""},
		{"lite-arm64", "2026-04-01", ""},
	} {
		e, _ := Find(tt.id)
		if got := c.Cached(e, tt.version); got != tt.want {
			t.Errorf("Cached(%s, %s) = %q, want %q", tt.id, tt.version, got, tt.want)
		}
	}
	if got := c.CachedImages(); !slices.Equal(got, []string{full, liteImage}) {
		t.Errorf("CachedImages = %q", got)
	}
}

func TestRemove(t *testing.T) {
	c := Catalog{Dir: t.TempDir()}
	path := filepath.Join(c.Dir, liteName)
	other := date + "-raspios-forky-arm64.img.xz"
	for _, name := range []string{liteName, liteName + ".part", liteName + ".sha256", other} {
		write(t, filepath.Join(c.Dir, name), nil)
	}
	for range 2 { // the second time there is nothing left
		if err := c.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if got := fileNames(t, c.Dir); !slices.Equal(got, []string{other}) {
		t.Errorf("files = %q, want only %q", got, other)
	}
}

func TestClear(t *testing.T) {
	ours := []string{
		liteName, liteName + ".sha256",
		"2026-04-01-raspios-trixie-armhf-full.img.xz.part",
		"2026-04-01-raspios-trixie-arm64.img.xz",
	}
	foreign := []string{
		"2026-04-01-raspios-trixie-arm64.img",
		"2026-04-01-raspios-trixie-arm64.img.xz.bak",
		"copy of " + liteName,
		"mine.img.xz",
	}
	for _, tt := range []struct {
		name string
		keep []string
	}{{"only ours", nil}, {"with foreign files", foreign}} {
		t.Run(tt.name, func(t *testing.T) {
			c := Catalog{Dir: filepath.Join(t.TempDir(), "cache")}
			for _, name := range slices.Concat(ours, tt.keep) {
				write(t, filepath.Join(c.Dir, name), []byte("12345"))
			}
			files, size, err := c.Clear()
			if err != nil || files != 3 || size != 20 {
				t.Errorf("Clear = %d, %d, %v, want 3, 20", files, size, err)
			}
			if tt.keep == nil {
				if _, err := os.Stat(c.Dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the empty directory is still there: %v", err)
				}
			} else if got := fileNames(t, c.Dir); !slices.Equal(got, tt.keep) {
				t.Errorf("left %q, want %q", got, tt.keep)
			}
		})
	}
	if files, size, err := (Catalog{Dir: filepath.Join(t.TempDir(), "missing")}).Clear(); files != 0 || size != 0 || err != nil {
		t.Errorf("missing directory: %d, %d, %v", files, size, err)
	}
}
