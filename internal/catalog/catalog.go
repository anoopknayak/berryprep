package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anoopknayak/berryprep/internal/image"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/system"
)

type Catalog struct {
	Base   string // download server, without a slash at the end
	Dir    string // where downloads are kept
	Runner system.Runner
}

// Image is one version of an edition.
type Image struct {
	Path   string // where it is or will be in the cache
	URL    string
	Bytes  int64 // download size
	SHA256 string
	Table  layout.Table
}

const (
	partial  = ".part"
	checksum = ".sha256"
)

var (
	// ownFile matches everything that Download creates.
	ownFile = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-raspios-[a-z]+-(?:arm64|armhf)(?:-lite|-full)?\.img\.xz(\.part|\.sha256)?$`)

	errNotFound = errors.New("404 Not Found")
)

// afterDate matches the image's file name without the date. The Debian release
// in it is not known in advance.
func afterDate(e Edition) string {
	return `-raspios-[a-z]+` + e.suffix + `\.img\.xz`
}

func (c Catalog) seriesURL(e Edition) string {
	return c.Base + "/" + e.series + "/images/"
}

// Versions lists the supported releases, newest first.
func (c Catalog) Versions(ctx context.Context, e Edition) ([]string, error) {
	url := c.seriesURL(e)
	page, err := fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	link := regexp.MustCompile(`href="` + e.series + `-(\d{4}-\d{2}-\d{2})/"`)
	var versions []string
	for _, m := range link.FindAllSubmatch(page, -1) {
		if v := string(m[1]); v >= Oldest {
			versions = append(versions, v)
		}
	}
	if versions == nil {
		return nil, fmt.Errorf("%s: no supported versions are listed", url)
	}
	slices.Sort(versions)
	slices.Reverse(versions)
	return versions, nil
}

// Discover looks up all editions. When some fail it returns the others along
// with the error.
func (c Catalog) Discover(ctx context.Context) ([]Listing, error) {
	versions := make([][]string, len(Editions))
	errs := make([]error, len(Editions))
	var wg sync.WaitGroup
	for i, e := range Editions {
		wg.Go(func() { versions[i], errs[i] = c.Versions(ctx, e) })
	}
	wg.Wait()

	var listings []Listing
	for i, e := range Editions {
		if errs[i] == nil {
			listings = append(listings, Listing{e, versions[i]})
		}
	}
	return listings, errors.Join(errs...)
}

// Resolve looks up a release date, without downloading the image.
func (c Catalog) Resolve(ctx context.Context, e Edition, version string) (Image, error) {
	dir := c.seriesURL(e) + e.series + "-" + version + "/"
	page, err := fetch(ctx, dir)
	if errors.Is(err, errNotFound) {
		return Image{}, fmt.Errorf("there is no version %s of %s: run with --list-os to see the versions", version, e.Name)
	}
	if err != nil {
		return Image{}, err
	}
	m := regexp.MustCompile(`href="(\d{4}-\d{2}-\d{2}(` + afterDate(e) + `))"`).FindSubmatch(page)
	if m == nil {
		return Image{}, fmt.Errorf("%s: no image of %s is listed", dir, e.Name)
	}
	// Some images are dated a day before their release. In the cache they get
	// the release date, so that Cached finds them without asking the server.
	img := Image{Path: filepath.Join(c.Dir, version+string(m[2])), URL: dir + string(m[1])}

	raw, err := fetch(ctx, img.URL+checksum)
	if err != nil {
		return Image{}, err
	}
	if img.SHA256, err = image.ParseChecksum(raw); err != nil {
		return Image{}, fmt.Errorf("%s: %w", img.URL+checksum, err)
	}
	if img.Bytes, img.Table, err = c.inspect(ctx, img.URL); err != nil {
		return Image{}, err
	}
	return img, nil
}

// inspect reads the size and the partition table, which is at the very start
// of the image, and drops the rest of the download.
func (c Catalog) inspect(ctx context.Context, url string) (int64, layout.Table, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := get(ctx, url, 0)
	if err != nil {
		return 0, layout.Table{}, err
	}
	defer resp.Body.Close()
	if resp.ContentLength <= 0 {
		return 0, layout.Table{}, fmt.Errorf("%s: the server did not say how large the image is", url)
	}
	table, err := image.TableFrom(ctx, c.Runner, resp.Body)
	if err != nil {
		return 0, table, fmt.Errorf("%s: %w", url, err)
	}
	return resp.ContentLength, table, nil
}

// Download fetches the image into the cache and continues an earlier attempt
// if there is one. The caller has to compare the checksum afterwards.
func (c Catalog) Download(ctx context.Context, img Image, progress func(done, total int64)) error {
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return err
	}
	part := img.Path + partial
	f, err := openLocked(part)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := os.Stat(img.Path); err == nil {
		return os.Remove(part) // another run finished it in the meantime
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == img.Bytes {
		progress(img.Bytes, img.Bytes)
	} else if err := c.fill(ctx, f, img, info.Size(), progress); err != nil {
		return err
	}

	// The final name marks a complete download, so it comes last.
	line := img.SHA256 + "  " + filepath.Base(img.Path) + "\n"
	if err := os.WriteFile(img.Path+checksum, []byte(line), 0o644); err != nil {
		return err
	}
	return os.Rename(part, img.Path)
}

// openLocked opens a partial download that no other run is working on. The
// lock ends when the file is closed.
func openLocked(part string) (*os.File, error) {
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		opened, err1 := f.Stat()
		named, err2 := os.Stat(part)
		if err1 == nil && err2 == nil && os.SameFile(opened, named) {
			return f, nil
		}
		// The other run renamed it just before the lock was free.
	}
	f.Close()
	return nil, errors.New("this image is already being downloaded by another berryprep: wait for it to finish, then run this again")
}

// fill downloads what is missing from f, which has done bytes so far.
func (c Catalog) fill(ctx context.Context, f *os.File, img Image, done int64, progress func(done, total int64)) error {
	if done > img.Bytes {
		done = 0
	}
	if err := c.checkSpace(img.Bytes - done); err != nil {
		return err
	}
	resp, err := get(ctx, img.URL, done)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		done = 0 // the server sends everything again
	}
	// Checked before the file is touched: a sign-in page must not replace it.
	if resp.ContentLength != img.Bytes-done {
		return fmt.Errorf("%s: the server sent something other than the image; try again later", img.URL)
	}

	if err := f.Truncate(done); err != nil {
		return err
	}
	progress(done, img.Bytes)
	if _, err := io.Copy(f, &counter{Reader: resp.Body, done: done, total: img.Bytes, progress: progress}); err != nil {
		return fmt.Errorf("download stopped, run again to continue it: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != img.Bytes {
		return fmt.Errorf("%s has %d bytes instead of %d: run again", f.Name(), info.Size(), img.Bytes)
	}
	return nil
}

// counter reports at most ten times a second.
type counter struct {
	io.Reader
	done, total int64
	progress    func(done, total int64)
	last        time.Time
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.done += int64(n)
	if now := time.Now(); n > 0 && (c.done == c.total || now.Sub(c.last) >= 100*time.Millisecond) {
		c.last = now
		c.progress(c.done, c.total)
	}
	return n, err
}

func (c Catalog) checkSpace(need int64) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(c.Dir, &fs); err != nil {
		return fmt.Errorf("%s: %w", c.Dir, err)
	}
	if free := int64(fs.Bavail) * int64(fs.Bsize); free < need {
		return fmt.Errorf("not enough space in %s: the download needs %s but only %s is free", c.Dir, layout.FormatSize(need), layout.FormatSize(free))
	}
	return nil
}

// Cached is the path of a complete download, or "".
func (c Catalog) Cached(e Edition, version string) string {
	name := regexp.MustCompile("^" + regexp.QuoteMeta(version) + afterDate(e) + "$")
	for _, path := range c.CachedImages() {
		if name.MatchString(filepath.Base(path)) {
			return path
		}
	}
	return ""
}

// CachedImages lists all complete downloads.
func (c Catalog) CachedImages() []string {
	entries, _ := os.ReadDir(c.Dir) // no directory: nothing was downloaded yet
	var paths []string
	for _, e := range entries {
		if m := ownFile.FindStringSubmatch(e.Name()); m != nil && m[1] == "" {
			paths = append(paths, filepath.Join(c.Dir, e.Name()))
		}
	}
	return paths
}

// Remove deletes one image and what belongs to it.
func (c Catalog) Remove(path string) error {
	for _, suffix := range []string{"", partial, checksum} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Clear deletes all downloads and leaves any other files alone. It returns how
// many images there were, partial ones included, and the space they took.
func (c Catalog) Clear() (files int, bytes int64, err error) {
	entries, err := os.ReadDir(c.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		if !ownFile.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return files, bytes, err
		}
		if err := os.Remove(filepath.Join(c.Dir, e.Name())); err != nil {
			return files, bytes, err
		}
		bytes += info.Size()
		if !strings.HasSuffix(e.Name(), checksum) {
			files++
		}
	}
	// Refused when something else is in there, or when it is a link to another
	// place. Neither is a problem.
	_ = syscall.Rmdir(c.Dir)
	return files, bytes, nil
}

// fetch reads a small file.
func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := get(ctx, url, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	return body, nil
}

// get starts a request for the bytes from offset on. The answer may still be
// the whole file, with status 200.
func get(ctx context.Context, url string, offset int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return resp, nil
	case resp.StatusCode == http.StatusPartialContent && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)):
		return resp, nil
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", url, errNotFound)
	}
	return nil, fmt.Errorf("%s: unexpected answer: %s", url, resp.Status)
}
