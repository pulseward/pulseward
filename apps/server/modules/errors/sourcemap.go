// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
)

// Source map v3 (https://tc39.es/ecma426/) parsing and position lookup. Own decoder rather than a
// dependency: the format is small (base64 VLQ plus relative deltas) and the lookup we need is one
// binary search. Index maps ("sections", Turbopack's output) are flattened into one regular map;
// sections referring to a map by "url" are not supported.

// segment is one decoded mapping. src and name are -1 when the segment has none.
type segment struct {
	col, src, line, origCol, name int32
}

type sourceMap struct {
	sources   []string // resolved against sourceRoot and the map's URL
	contents  []string // sourcesContent, "" when absent
	names     []string
	lineStart []int32 // segs[lineStart[i]:lineStart[i+1]] are generated line i, sorted by col
	segs      []segment
}

// maxIndexLines caps the generated lines of an index map (a line table of 64 MiB at most), which
// section offsets could otherwise make arbitrarily long from a few bytes.
const maxIndexLines = 1 << 24

// maxSegments caps the decoded mappings (20 bytes each, 120 MiB): two characters of a map make one.
// It keeps a parsed map small enough for the cache.
const maxSegments = 6 << 20

var errSegments = errors.New("source map: too many mappings")

// parseSourceMap parses a source map found at mapURL (used to resolve relative sources).
func parseSourceMap(data []byte, mapURL string) (*sourceMap, error) {
	return parseMap(data, mapURL, true)
}

func parseMap(data []byte, mapURL string, index bool) (*sourceMap, error) {
	if bytes.HasPrefix(data, []byte(")]}'")) { // XSSI guard prefix: skip its line
		_, data, _ = bytes.Cut(data, []byte("\n"))
	}
	var raw struct {
		Version        int               `json:"version"`
		SourceRoot     string            `json:"sourceRoot"`
		Sources        []*string         `json:"sources"`
		SourcesContent []*string         `json:"sourcesContent"`
		Names          []string          `json:"names"`
		Mappings       string            `json:"mappings"`
		Sections       []json.RawMessage `json:"sections"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("source map: %w", err)
	}
	if raw.Sections != nil {
		if !index {
			return nil, errors.New("source map: nested index maps are not supported")
		}
		return parseSections(raw.Sections, mapURL)
	}
	if raw.Version != 3 {
		return nil, fmt.Errorf("source map: version %d", raw.Version)
	}
	sm := &sourceMap{names: raw.Names, sources: make([]string, len(raw.Sources)), contents: make([]string, len(raw.Sources))}
	for i, s := range raw.Sources {
		if s != nil {
			sm.sources[i] = resolveSource(mapURL, raw.SourceRoot, *s)
		}
		if i < len(raw.SourcesContent) && raw.SourcesContent[i] != nil {
			sm.contents[i] = *raw.SourcesContent[i]
		}
	}
	var err error
	if sm.lineStart, sm.segs, err = decodeMappings(raw.Mappings, len(sm.sources), len(sm.names)); err != nil {
		return nil, err
	}
	return sm, nil
}

// parseSections flattens an index map: each section's map is parsed and its segments shifted by
// the section's offset (the column only on its first line). Sections must be ordered.
func parseSections(sections []json.RawMessage, mapURL string) (*sourceMap, error) {
	sm := &sourceMap{lineStart: []int32{0}}
	for _, rs := range sections {
		var sec struct {
			Offset struct {
				Line, Column int32
			} `json:"offset"`
			Map json.RawMessage `json:"map"`
		}
		if err := json.Unmarshal(rs, &sec); err != nil {
			return nil, fmt.Errorf("source map: section: %w", err)
		}
		if sec.Map == nil {
			return nil, errors.New("source map: sections without an inline map are not supported")
		}
		if sec.Offset.Line < int32(len(sm.lineStart)-1) || sec.Offset.Column < 0 {
			return nil, errors.New("source map: sections out of order")
		}
		sub, err := parseMap(sec.Map, mapURL, false)
		if err != nil {
			return nil, err
		}
		// The offsets are not paid for in bytes like a regular map's lines (one ";" each): cap the line
		// table at maxIndexLines and keep shifted columns within int32.
		if int64(sec.Offset.Line)+int64(len(sub.lineStart)) > maxIndexLines {
			return nil, errors.New("source map: section offset too large")
		}
		for _, sg := range sub.segs[:sub.lineStart[min(1, len(sub.lineStart)-1)]] {
			if int64(sg.col)+int64(sec.Offset.Column) > math.MaxInt32 {
				return nil, errors.New("source map: section offset too large")
			}
		}
		if len(sm.segs)+len(sub.segs) > maxSegments {
			return nil, errSegments
		}
		srcBase, nameBase := int32(len(sm.sources)), int32(len(sm.names))
		sm.sources = append(sm.sources, sub.sources...)
		sm.contents = append(sm.contents, sub.contents...)
		sm.names = append(sm.names, sub.names...)
		for l := 0; l+1 < len(sub.lineStart); l++ {
			for int32(len(sm.lineStart)-1) < sec.Offset.Line+int32(l) { // close lines up to this one
				sm.lineStart = append(sm.lineStart, int32(len(sm.segs)))
			}
			for _, sg := range sub.segs[sub.lineStart[l]:sub.lineStart[l+1]] {
				if l == 0 {
					sg.col += sec.Offset.Column
				}
				if sg.src >= 0 {
					sg.src += srcBase
				}
				if sg.name >= 0 {
					sg.name += nameBase
				}
				sm.segs = append(sm.segs, sg)
			}
		}
	}
	sm.lineStart = append(sm.lineStart, int32(len(sm.segs)))
	return sm, nil
}

// size estimates the bytes a parsed map holds, for the cache's cap.
func (sm *sourceMap) size() int64 {
	n := int64(len(sm.segs))*20 + int64(len(sm.lineStart))*4
	for _, s := range slices.Concat(sm.sources, sm.contents, sm.names) {
		n += int64(len(s)) + 16
	}
	return n
}

// lookup finds the mapping of a 0-based generated position: the last segment of the line that
// starts at or before col. ok is false if there is none or it maps to no source.
func (sm *sourceMap) lookup(line, col int) (segment, bool) {
	if line < 0 || line+1 >= len(sm.lineStart) {
		return segment{}, false
	}
	segs := sm.segs[sm.lineStart[line]:sm.lineStart[line+1]]
	i, _ := slices.BinarySearchFunc(segs, int32(col)+1, func(s segment, c int32) int { return int(s.col) - int(c) })
	if i == 0 || segs[i-1].src < 0 {
		return segment{}, false
	}
	return segs[i-1], true
}

const b64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

var b64Val = func() (t [256]int8) {
	for i := range t {
		t[i] = -1
	}
	for i := range len(b64) {
		t[b64[i]] = int8(i)
	}
	return t
}()

var errMappings = errors.New("source map: malformed mappings")

// vlq decodes one base64 VLQ value starting at s[i] and returns it and the next index.
func vlq(s string, i int) (int32, int, error) {
	var v int64
	for shift := 0; ; shift += 5 {
		if i >= len(s) || shift > 30 {
			return 0, 0, errMappings
		}
		d := b64Val[s[i]]
		if d < 0 {
			return 0, 0, errMappings
		}
		i++
		v |= int64(d&31) << shift
		if d&32 == 0 {
			break
		}
	}
	neg := v&1 == 1
	v >>= 1
	if neg {
		v = -v
	}
	if v > math.MaxInt32 || v < math.MinInt32 {
		return 0, 0, errMappings
	}
	return int32(v), i, nil
}

// decodeMappings decodes the "mappings" string. Generated columns are relative within a line;
// source, original line, original column and name are relative across the whole string.
func decodeMappings(s string, nSources, nNames int) ([]int32, []segment, error) {
	lineStart := []int32{0}
	var segs []segment
	var col, src, line, ocol, name int32
	for i := 0; i < len(s); {
		switch s[i] {
		case ';':
			lineStart = append(lineStart, int32(len(segs)))
			col = 0
			i++
			continue
		case ',':
			i++
			continue
		}
		var f [5]int32
		n := 0
		for i < len(s) && s[i] != ',' && s[i] != ';' {
			if n == len(f) {
				return nil, nil, errMappings
			}
			v, next, err := vlq(s, i)
			if err != nil {
				return nil, nil, err
			}
			f[n], i, n = v, next, n+1
		}
		if n != 1 && n != 4 && n != 5 {
			return nil, nil, errMappings
		}
		col += f[0]
		sg := segment{col: col, src: -1, name: -1}
		if n >= 4 {
			src, line, ocol = src+f[1], line+f[2], ocol+f[3]
			if src < 0 || int(src) >= nSources || line < 0 || ocol < 0 {
				return nil, nil, errMappings
			}
			sg.src, sg.line, sg.origCol = src, line, ocol
		}
		if n == 5 {
			if name += f[4]; name < 0 || int(name) >= nNames {
				return nil, nil, errMappings
			}
			sg.name = name
		}
		if col < 0 {
			return nil, nil, errMappings
		}
		if len(segs) == maxSegments {
			return nil, nil, errSegments
		}
		segs = append(segs, sg)
	}
	lineStart = append(lineStart, int32(len(segs)))
	for i := 0; i+1 < len(lineStart); i++ { // generators emit sorted lines; sort the rare exception
		line := segs[lineStart[i]:lineStart[i+1]]
		if !slices.IsSortedFunc(line, func(a, b segment) int { return int(a.col) - int(b.col) }) {
			slices.SortStableFunc(line, func(a, b segment) int { return int(a.col) - int(b.col) })
		}
	}
	return lineStart, segs, nil
}

// resolveSource prefixes sourceRoot and resolves the result against the map's URL. "~/" (any
// scheme and host, as in bundle URLs) is kept.
func resolveSource(mapURL, root, src string) string {
	if root != "" && !hasScheme(src) && !strings.HasPrefix(src, "/") {
		src = strings.TrimSuffix(root, "/") + "/" + src
	}
	if hasScheme(src) || mapURL == "" {
		return src
	}
	return resolveURL(mapURL, src)
}

// resolveURL resolves ref against base; both may use the "~/" prefix.
func resolveURL(base, ref string) string {
	const tilde = "http://~"
	if hasScheme(ref) {
		return ref
	}
	if r, ok := strings.CutPrefix(ref, "~/"); ok {
		ref = "/" + r
		base = "~/"
	}
	b, err := url.Parse(strings.Replace(base, "~/", tilde+"/", 1))
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	out := b.ResolveReference(r).String()
	if rest, ok := strings.CutPrefix(out, tilde+"/"); ok {
		return "~/" + rest
	}
	return out
}

func hasScheme(s string) bool {
	i := strings.Index(s, ":")
	if i <= 0 {
		return false
	}
	for _, c := range s[:i] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// sourceFilename is the display path of a resolved source: scheme, host, "~/" and leading "./"
// and "/" removed. webpack://app/./src/a.ts and ~/src/a.ts both become src/a.ts.
func sourceFilename(abs string) string {
	s, ok := strings.CutPrefix(abs, "~/")
	if !ok && hasScheme(abs) {
		_, s, _ = strings.Cut(abs, ":")
		if rest, ok := strings.CutPrefix(s, "//"); ok {
			_, s, _ = strings.Cut(rest, "/") // drop the host
		}
	}
	for {
		switch {
		case strings.HasPrefix(s, "./"):
			s = s[2:]
		case strings.HasPrefix(s, "/"):
			s = s[1:]
		default:
			return s
		}
	}
}

// vendorSource reports sources that are not the app's own code: dependencies and bundler runtime.
func vendorSource(path string) bool {
	return strings.Contains(path, "node_modules/") || strings.Contains(path, "\x00") ||
		strings.HasPrefix(path, "webpack/") || strings.HasPrefix(path, "(webpack)") || strings.HasPrefix(path, "vite/")
}

// sourceLines returns up to maxContextLines lines before, the line itself and lines after the
// 0-based line of content.
func sourceLines(content string, line int) (pre []string, cur string, post []string, ok bool) {
	lines := strings.Split(content, "\n")
	if line < 0 || line >= len(lines) {
		return nil, "", nil, false
	}
	trim := func(ls []string) []string {
		out := make([]string, len(ls))
		for i, l := range ls {
			out[i] = clip(strings.TrimSuffix(l, "\r"))
		}
		return out
	}
	pre = trim(lines[max(0, line-maxContextLines):line])
	post = trim(lines[line+1 : min(len(lines), line+1+maxContextLines)])
	return pre, trim(lines[line : line+1])[0], post, true
}
