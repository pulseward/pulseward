// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Symbolication rewrites minified JavaScript frames to their original location with the uploaded
// source maps (upload.go). It runs at ingest, before grouping, so issues group by original files
// and functions and stay stable across rebuilds. To keep ingest fast and bounded: parsed maps (and
// misses) are cached in memory under a hard byte cap, parsing runs at most mapParsers at a time,
// and one event gets symbolicateBudget; whatever is not done by then stays minified.
//
// A frame is looked up by debug ID first (debug_meta.images of type "sourcemap", whose code_file
// is the frame's abs_path), then by release, dist and URL. The original function name comes from
// the name mapped at the caller's call site (the frame before it), as Sentry's legacy processor did.

const (
	mapCacheBytes = 256 << 20
	mapMissTTL    = time.Minute // until a lookup without a map is retried
	// A cached map is loaded again after mapTTL, which bumps its bundle's last_used_at (at most
	// daily, hence the extra hour): retention deletes bundles not used for long.
	mapTTL = 25 * time.Hour
	// maxEventMaps are the script locations looked up per event.
	maxEventMaps      = 100
	mapParsers        = 2
	symbolicateBudget = 3 * time.Second
)

var (
	maps      = newMapCache(mapCacheBytes)
	parseSlot = make(chan struct{}, mapParsers)
)

type cacheEntry struct {
	key, project string
	sm           *sourceMap // nil: no map
	size         int64
	expires      time.Time
}

// mapCache is an LRU of parsed source maps keyed by project and lookup.
type mapCache struct {
	mu    sync.Mutex
	ll    *list.List
	items map[string]*list.Element
	size  int64
	cap   int64
}

func newMapCache(capBytes int64) *mapCache {
	return &mapCache{ll: list.New(), items: map[string]*list.Element{}, cap: capBytes}
}

func (c *mapCache) get(key string) (*sourceMap, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if time.Now().After(e.expires) {
		c.remove(el)
		return nil, false
	}
	c.ll.MoveToFront(el)
	return e.sm, true
}

// put caches sm for mapTTL (nil, a miss, for mapMissTTL). A map larger than half the cap is not cached.
func (c *mapCache) put(key, project string, sm *sourceMap) {
	e := &cacheEntry{key: key, project: project, sm: sm, size: int64(len(key)) + 64, expires: time.Now().Add(mapTTL)}
	if sm == nil {
		e.expires = time.Now().Add(mapMissTTL)
	} else {
		e.size += sm.size()
	}
	if e.size > c.cap/2 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.remove(el)
	}
	c.items[key] = c.ll.PushFront(e)
	c.size += e.size
	for c.size > c.cap {
		c.remove(c.ll.Back())
	}
}

func (c *mapCache) remove(el *list.Element) {
	e := c.ll.Remove(el).(*cacheEntry)
	delete(c.items, e.key)
	c.size -= e.size
}

// dropProject forgets everything about a project, after its bundles changed.
func (c *mapCache) dropProject(project string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for el := c.ll.Front(); el != nil; {
		next := el.Next()
		if el.Value.(*cacheEntry).project == project {
			c.remove(el)
		}
		el = next
	}
}

// debugImages maps code_file to debug ID for the event's source map images.
func debugImages(raw map[string]any) map[string]string {
	dm, _ := raw["debug_meta"].(map[string]any)
	imgs, _ := dm["images"].([]any)
	out := map[string]string{}
	for _, x := range imgs {
		img, _ := x.(map[string]any)
		if img == nil || str(img["type"]) != "sourcemap" {
			continue
		}
		if id := debugID(str(img["debug_id"])); id != "" && str(img["code_file"]) != "" {
			out[str(img["code_file"])] = id
		}
	}
	return out
}

// debugID returns s as a lowercase dashed UUID, or "".
func debugID(s string) string {
	h := eventID(s)
	if h == "" {
		return ""
	}
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// symbolicate rewrites the event's JavaScript frames in place. Failures leave frames as they are.
func (m *Module) symbolicate(ctx context.Context, projectID string, raw map[string]any, n *normalized) {
	images := debugImages(raw)
	if len(images) == 0 && n.Release == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, symbolicateBudget)
	defer cancel()
	// Each location is looked up once per event: a map too large for the cache is parsed once, not per frame.
	seen := map[string]*sourceMap{}
	mapOf := func(loc string) *sourceMap {
		sm, ok := seen[loc]
		if ok || len(seen) >= maxEventMaps || ctx.Err() != nil {
			return sm
		}
		sm, err := m.mapFor(ctx, projectID, images[loc], n.Release, n.Dist, loc)
		if err != nil && ctx.Err() == nil {
			m.deps.Log.Warn("symbolicate", "project", projectID, "err", err)
		}
		seen[loc] = sm
		return sm
	}
	visit := func(st *Stacktrace) {
		if st == nil {
			return
		}
		type hit struct {
			sm  *sourceMap
			seg segment
		}
		hits := make([]*hit, len(st.Frames))
		for i := range st.Frames {
			f := &st.Frames[i]
			loc := cmp.Or(f.AbsPath, f.Filename)
			if f.Lineno == 0 || f.Colno == 0 || loc == "" {
				continue
			}
			sm := mapOf(loc)
			if sm == nil {
				continue
			}
			if seg, ok := sm.lookup(f.Lineno-1, f.Colno-1); ok {
				hits[i] = &hit{sm, seg}
			}
		}
		for i, h := range hits {
			if h == nil {
				continue
			}
			f := &st.Frames[i]
			// The caller's call site names the function this frame runs in.
			if i > 0 && hits[i-1] != nil && hits[i-1].seg.name >= 0 {
				f.Function = clip(hits[i-1].sm.names[hits[i-1].seg.name])
			}
			f.RawFilename, f.RawLineno, f.RawColno = cmp.Or(f.AbsPath, f.Filename), f.Lineno, f.Colno
			f.AbsPath = clip(h.sm.sources[h.seg.src])
			f.Filename = clip(sourceFilename(f.AbsPath))
			f.Module = ""
			f.Lineno, f.Colno = int(h.seg.line)+1, int(h.seg.origCol)+1
			f.InApp = !vendorSource(f.Filename)
			f.PreContext, f.ContextLine, f.PostContext = nil, "", nil
			if pre, cur, post, ok := sourceLines(h.sm.contents[h.seg.src], int(h.seg.line)); ok && h.sm.contents[h.seg.src] != "" {
				f.PreContext, f.ContextLine, f.PostContext = pre, cur, post
			}
		}
	}
	for i := range n.Exceptions {
		visit(n.Exceptions[i].Stacktrace)
	}
	for i := range n.Threads {
		visit(n.Threads[i].Stacktrace)
	}
}

// unmappedNote names the browser JavaScript frames symbolicate left minified (no matching source
// map, or the budget ran out), or "": in-app frames of an http(s) script with line and column and no
// raw location (set only when a map rewrote the frame).
func unmappedNote(n *normalized) string {
	if n.Platform != "javascript" {
		return ""
	}
	count := 0
	visit := func(st *Stacktrace) {
		if st == nil {
			return
		}
		for _, f := range st.Frames {
			loc := cmp.Or(f.AbsPath, f.Filename)
			if f.InApp && f.RawFilename == "" && f.Lineno > 0 && f.Colno > 0 &&
				(strings.HasPrefix(loc, "http://") || strings.HasPrefix(loc, "https://")) {
				count++
			}
		}
	}
	for _, ex := range n.Exceptions {
		visit(ex.Stacktrace)
	}
	for _, t := range n.Threads {
		visit(t.Stacktrace)
	}
	if count == 0 {
		return ""
	}
	how := "no source map matched the frames' debug IDs"
	if n.Release != "" {
		how += " or release " + n.Release
	}
	frames := "1 in-app frame"
	if count > 1 {
		frames = strconv.Itoa(count) + " in-app frames"
	}
	return frames + " may be minified: " + how + ". Upload the source maps of this build to see original files and lines."
}

// mapFor returns the parsed source map for a frame location, or nil if there is none.
func (m *Module) mapFor(ctx context.Context, projectID, debugID, release, dist, loc string) (*sourceMap, error) {
	if debugID != "" {
		key := "d\x00" + projectID + "\x00" + debugID
		if sm, ok := maps.get(key); ok {
			return sm, nil
		}
		sm, err := m.loadMap(ctx, projectID, key, func() (string, string, []byte, error) {
			// The oldest bundle wins a debug ID, so a later upload cannot replace the map of a build.
			// Debug IDs are content hashes: collisions are not legit.
			return m.mapRow(ctx, `SELECT f.bundle_id::text, f.url, f.data FROM errors.artifact_files f
				JOIN errors.artifact_bundles b ON b.id = f.bundle_id
				WHERE f.project_id = $1 AND f.debug_id = $2 AND f.type = 'source_map' AND f.data IS NOT NULL
				ORDER BY b.created_at LIMIT 1`, projectID, debugID)
		})
		if sm != nil || err != nil {
			return sm, err
		}
	}
	if release == "" {
		return nil, nil
	}
	key := "r\x00" + projectID + "\x00" + release + "\x00" + dist + "\x00" + loc
	if sm, ok := maps.get(key); ok {
		return sm, nil
	}
	return m.loadMap(ctx, projectID, key, func() (string, string, []byte, error) {
		var bundle, fileURL, ref string
		err := m.deps.Pool.QueryRow(ctx, `SELECT f.bundle_id::text, f.url, f.sourcemap FROM errors.artifact_files f
			JOIN errors.artifact_bundles b ON b.id = f.bundle_id
			WHERE f.project_id = $1 AND b.release = $2 AND b.dist = $3 AND f.url = ANY($4) AND f.type = 'minified_source'
			ORDER BY b.created_at DESC LIMIT 1`, projectID, release, dist, urlCandidates(loc)).Scan(&bundle, &fileURL, &ref)
		if err != nil {
			return "", "", nil, err
		}
		mapURL := resolveURL(fileURL, cmp.Or(ref, fileURL+".map"))
		return m.mapRow(ctx, `SELECT f.bundle_id::text, f.url, f.data FROM errors.artifact_files f
			JOIN errors.artifact_bundles b ON b.id = f.bundle_id
			WHERE f.project_id = $1 AND b.release = $2 AND b.dist = $3 AND f.url = ANY($4) AND f.type = 'source_map' AND f.data IS NOT NULL
			ORDER BY f.bundle_id = $5::uuid DESC, b.created_at DESC LIMIT 1`, projectID, release, dist, urlCandidates(mapURL), bundle)
	})
}

func (m *Module) mapRow(ctx context.Context, sql string, args ...any) (bundle, mapURL string, data []byte, err error) {
	err = m.deps.Pool.QueryRow(ctx, sql, args...).Scan(&bundle, &mapURL, &data)
	return
}

// loadMap runs find (bundle ID, map URL, map data; pgx.ErrNoRows when there is none), parses
// the map and caches the result, including a miss or an unparsable map.
func (m *Module) loadMap(ctx context.Context, projectID, key string, find func() (string, string, []byte, error)) (*sourceMap, error) {
	select {
	case parseSlot <- struct{}{}:
		defer func() { <-parseSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if sm, ok := maps.get(key); ok { // parsed by another event while this one waited
		return sm, nil
	}
	bundle, mapURL, data, err := find()
	if errors.Is(err, pgx.ErrNoRows) {
		maps.put(key, projectID, nil)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find source map: %w", err)
	}
	sm, err := parseSourceMap(data, mapURL)
	if err != nil {
		m.deps.Log.Warn("symbolicate: bad source map", "project", projectID, "bundle", bundle, "err", err)
		maps.put(key, projectID, nil)
		return nil, nil
	}
	maps.put(key, projectID, sm)
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE errors.artifact_bundles SET last_used_at = now()
		WHERE id = $1 AND last_used_at < now() - interval '1 day'`, bundle); err != nil {
		m.deps.Log.Warn("symbolicate: bump bundle", "bundle", bundle, "err", err)
	}
	return sm, nil
}

// urlCandidates are the bundle URLs a frame location can match: as is and with "~" in place of
// scheme and host, each with and without query and fragment.
func urlCandidates(loc string) []string {
	bare, _, _ := strings.Cut(loc, "#")
	noQuery, _, _ := strings.Cut(bare, "?")
	out := []string{loc}
	for _, s := range []string{bare, noQuery} {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	for _, s := range out[:len(out):len(out)] {
		if strings.HasPrefix(s, "~/") {
			continue
		}
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			t := "~" + u.Path
			if !strings.HasPrefix(t, "~/") {
				t = "~/" + strings.TrimPrefix(t, "~")
			}
			if u.RawQuery != "" {
				t += "?" + u.RawQuery
			}
			out = append(out, t)
		}
	}
	return out
}
