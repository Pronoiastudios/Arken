package tools

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Result cache bounds. TTLs are short on purpose: the web moves, and a
// stale answer is worse than a slow one. Only successful outputs are
// cached — errors and empty searches always go back to the instance.
const (
	searchCacheMax   = 50
	searchCacheTTL   = 5 * time.Minute
	fetchCacheMax    = 20
	fetchCacheTTL    = 10 * time.Minute
	fetchCacheMaxOut = 256 << 10
)

// webcacheMaxBytes bounds the whole webcache/ directory. One PDF may be up
// to web_pdf_max_bytes, so without a total budget long research sessions
// would fill the disk silently.
const webcacheMaxBytes = 200 << 20

// staleDownloadAge bounds leftover .download-*.pdf temps from interrupted
// saves: younger files may belong to a concurrent fetch, older ones are
// crash debris.
const staleDownloadAge = time.Hour

type searchCacheEntry struct {
	page searchPage
	at   time.Time
}

type fetchCacheEntry struct {
	image               bool
	out                 string
	at                  time.Time
	savedPath, savedDir string
	savedInfo           os.FileInfo
}

// Keep the results immutable. IDs and repeated snippets depend on
// the receiving session and batch, including on a cache hit.
func (w *WebsearchTool) getSearch(key string) (searchPage, bool) {
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	e, ok := w.searchCache[key]
	return e.page, ok && time.Since(e.at) <= searchCacheTTL
}

func (w *WebsearchTool) putSearch(key string, page searchPage) {
	if len(page.results) == 0 {
		return
	}
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	if _, replacing := w.searchCache[key]; !replacing && len(w.searchCache) >= searchCacheMax {
		var oldest string
		var oldestAt time.Time
		first := true
		for k, e := range w.searchCache {
			if first || e.at.Before(oldestAt) {
				oldest, oldestAt, first = k, e.at, false
			}
		}
		delete(w.searchCache, oldest)
	}
	w.searchCache[key] = searchCacheEntry{page: page, at: time.Now()}
}

func fetchCacheKey(rawURL string, maxCharsOverride int) string {
	return strings.TrimSpace(rawURL) + "\x00" + strconv.Itoa(maxCharsOverride)
}

func (w *WebsearchTool) getFetch(key string) (Result, bool) {
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	e, ok := w.fetchCache[key]
	if !ok || time.Since(e.at) > fetchCacheTTL {
		return Result{}, false
	}
	if e.savedPath != "" {
		if e.savedDir != execDir() {
			return Result{}, false
		}
		if _, blocked := protectedRoot(e.savedPath); blocked {
			return Result{}, false
		}
		info, err := os.Lstat(e.savedPath)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, e.savedInfo) || info.Size() != e.savedInfo.Size() || !info.ModTime().Equal(e.savedInfo.ModTime()) {
			return Result{}, false
		}
	}
	return e.result(), true
}

func (w *WebsearchTool) putFetch(key, out string) {
	w.putFetchEntry(key, fetchCacheEntry{out: out, at: time.Now()})
}

func (w *WebsearchTool) putFetchEntry(key string, entry fetchCacheEntry) {
	out := entry.out
	if len(out) > fetchCacheMaxOut {
		return
	}
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	if _, replacing := w.fetchCache[key]; !replacing && len(w.fetchCache) >= fetchCacheMax {
		var oldest string
		var oldestAt time.Time
		first := true
		for k, e := range w.fetchCache {
			if first || e.at.Before(oldestAt) {
				oldest, oldestAt, first = k, e.at, false
			}
		}
		delete(w.fetchCache, oldest)
	}
	w.fetchCache[key] = entry
}

// sweepWebcache enforces the directory budget after a save, deleting
// oldest-first. Re-fetching rewrites the file and refreshes its mtime, so
// age approximates last use. The just-written file is never a candidate,
// foreign non-PDF files are left alone, and stale download temps are
// cleaned. Best-effort: failures are ignored and never fail the save.
func sweepWebcache(dir, keep string, budget int64) (evicted int) {
	if _, blocked := protectedRoot(dir); blocked {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	type item struct {
		name string
		size int64
		mod  time.Time
	}
	var total int64
	var cands []item
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if _, blocked := protectedRoot(filepath.Join(dir, name)); blocked {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		if strings.HasPrefix(name, ".download-") {
			if time.Since(info.ModTime()) > staleDownloadAge {
				os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		if !strings.HasSuffix(strings.ToLower(name), ".pdf") && !downloadName.MatchString(name) {
			continue
		}
		total += info.Size()
		if name == keep {
			continue
		}
		cands = append(cands, item{name, info.Size(), info.ModTime()})
	}
	if total <= budget {
		return 0
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.Before(cands[j].mod) })
	for _, c := range cands {
		if total <= budget {
			break
		}
		if _, blocked := protectedRoot(filepath.Join(dir, c.name)); blocked {
			continue
		}
		if os.Remove(filepath.Join(dir, c.name)) == nil {
			total -= c.size
			evicted++
		}
	}
	return evicted
}

func (e fetchCacheEntry) result() Result {
	res := Result{Content: e.out}
	if e.image {
		res.Images = []string{e.savedPath}
	}
	return res
}

// Never use a remote filename or extension as a local path. Content-address
// the bytes so a refreshed image cannot change a different pending snapshot.
var downloadName = regexp.MustCompile(`^asset-[a-f0-9]{64}\.(bin|png|jpg|gif|webp)$`)

func (w *WebsearchTool) storeDownload(key string, final *url.URL, body []byte, media, detected string, attach bool) (Result, error) {
	ext := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp"}[detected]
	if ext == "" {
		ext = "bin"
	} else {
		media = detected
	}
	if media == "" {
		media = detected
	}
	name := fmt.Sprintf("asset-%x.%s", sha256.Sum256(body), ext)
	path, info, err := w.writeCacheFile(name, body)
	if err != nil {
		return Result{}, err
	}
	evicted := sweepWebcache(filepath.Dir(path), name, webcacheMaxBytes)
	out := fmt.Sprintf("Saved to web cache: %s (%s, %d bytes)\nSource: %s", path, media, len(body), final)
	if !attach {
		out += "\nSaved only. Contents were not inspected."
	}
	if evicted > 0 {
		out += fmt.Sprintf("\n[Removed %d older cache files to stay within budget]", evicted)
	}
	entry := fetchCacheEntry{out: out, image: attach, at: time.Now(), savedPath: path, savedDir: execDir(), savedInfo: info}
	w.putFetchEntry(key, entry)
	return entry.result(), nil
}

func (w *WebsearchTool) writeCacheFile(fname string, body []byte) (string, os.FileInfo, error) {
	dir := w.cacheDir
	if dir == "" {
		dir = filepath.Join(execDir(), "webcache")
	}
	dest := filepath.Join(dir, fname)
	if root, blocked := protectedRoot(dest); blocked {
		return "", nil, fmt.Errorf("web refuses to save downloads under protected path %s", root)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("could not create web cache %s: %v", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", nil, fmt.Errorf("could not save download: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", nil, fmt.Errorf("could not save download: %v", err)
	}
	// Pin validation to the inode we wrote, before publishing it. A later
	// replacement must invalidate this entry, even during PDF extraction.
	info, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", nil, fmt.Errorf("could not stat download: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return "", nil, fmt.Errorf("could not save download: %v", err)
	}
	if root, blocked := protectedRoot(dest); blocked {
		os.Remove(tmpName)
		return "", nil, fmt.Errorf("web refuses to save downloads under protected path %s", root)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		os.Remove(tmpName)
		return "", nil, fmt.Errorf("could not save download: %v", err)
	}
	return dest, info, nil
}
