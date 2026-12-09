// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestVLQ(t *testing.T) {
	for in, want := range map[string]int32{"A": 0, "C": 1, "D": -1, "gB": 16, "hB": -16, "2H": 123, "+/////D": math.MaxInt32} {
		got, next, err := vlq(in, 0)
		if err != nil || got != want || next != len(in) {
			t.Errorf("vlq(%q) = %d, %d, %v; want %d", in, got, next, err, want)
		}
	}
	for _, in := range []string{"", "g", "!", "gggggggB"} {
		if _, _, err := vlq(in, 0); err == nil {
			t.Errorf("vlq(%q): want error", in)
		}
	}
}

func TestDecodeMappings(t *testing.T) {
	// Line 0: col 0 -> src 0 1:0; col 2 -> src 0 1:2 name 0; col 4 unmapped. Line 1: col 1 -> src 1 2:3 (deltas carry over lines).
	lines, segs, err := decodeMappings("AACA,EAAEA,E;CCCC", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []segment{{0, 0, 1, 0, -1}, {2, 0, 1, 2, 0}, {4, -1, 0, 0, -1}, {1, 1, 2, 3, -1}}
	if !slices.Equal(segs, want) || !slices.Equal(lines, []int32{0, 3, 4}) {
		t.Fatalf("got %v %v", lines, segs)
	}
	sm := &sourceMap{sources: []string{"a", "b"}, contents: []string{"", ""}, names: []string{"n"}, lineStart: lines, segs: segs}
	for _, c := range []struct {
		line, col int
		ok        bool
		want      segment
	}{
		{0, 0, true, want[0]}, {0, 1, true, want[0]}, {0, 3, true, want[1]}, {0, 9, false, segment{}}, // col 4+ is unmapped
		{1, 0, false, segment{}}, {1, 5, true, want[3]}, {2, 0, false, segment{}}, {-1, 0, false, segment{}},
	} {
		got, ok := sm.lookup(c.line, c.col)
		if ok != c.ok || got != c.want {
			t.Errorf("lookup(%d, %d) = %v %v, want %v %v", c.line, c.col, got, ok, c.want, c.ok)
		}
	}
	for _, bad := range []string{"D", "AC", "AAAAAAA", "ACAA", "AAAAC"} { // negative column, 2 or 6 fields, source/name out of range
		if _, _, err := decodeMappings(bad, 1, 0); err == nil {
			t.Errorf("decodeMappings(%q): want error", bad)
		}
	}
}

// The fixtures are esbuild --bundle --minify output (testdata/sourcemaps); node reported the
// positions of the TypeError's frames: a.min.js 1:486 (in a), 1:540 (in u), 1:566 (in d).
func TestSourceMapFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/sourcemaps/a.min.js.map")
	if err != nil {
		t.Fatal(err)
	}
	sm, err := parseSourceMap(append([]byte(")]}'\n"), data...), "https://cdn.example.com/out/a.min.js.map")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sm.sources, []string{"https://cdn.example.com/src/main.js", "https://cdn.example.com/src/cart.js"}) {
		t.Fatalf("sources %v", sm.sources)
	}
	seg, ok := sm.lookup(0, 485)
	if !ok || sm.sources[seg.src] != "https://cdn.example.com/src/cart.js" || seg.line != 1 {
		t.Fatalf("throw site: %v %v", seg, ok)
	}
	pre, cur, post, ok := sourceLines(sm.contents[seg.src], int(seg.line))
	if !ok || !strings.Contains(cur, "cart.items.reduce") || len(pre) != 1 || len(post) != 5 {
		t.Fatalf("context %q %q %q", pre, cur, post)
	}
	seg, ok = sm.lookup(0, 539) // the call a(r) inside u: names totalPrice
	if !ok || sm.names[seg.name] != "totalPrice" {
		t.Fatalf("call site: %v %v", seg, ok)
	}
	if sm.size() <= int64(len(data))/4 {
		t.Errorf("size %d too small", sm.size())
	}
	nested := `{"version":3,"sections":[{"offset":{"line":0,"column":0},"map":{"version":3,"sections":[]}}]}`
	if _, err := parseSourceMap([]byte(nested), ""); err == nil {
		t.Error("nested index map: want error")
	}
}

// Turbopack emits index maps: sections with an offset and an inline map each.
func TestSourceMapSections(t *testing.T) {
	data := `{"version":3,"sections":[
		{"offset":{"line":0,"column":0},"map":{"version":3,"sources":["a.js"],"names":["f"],"mappings":"AAAAA;AACA"}},
		{"offset":{"line":1,"column":10},"map":{"version":3,"sources":["b.js"],"names":[],"mappings":"AAAA;AAEA"}}]}`
	sm, err := parseSourceMap([]byte(data), "https://x/out/c.js.map")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		line, col int
		src       string
		origLine  int32
	}{
		{0, 5, "https://x/out/a.js", 0},
		{1, 5, "https://x/out/a.js", 1},
		{1, 12, "https://x/out/b.js", 0}, // the second section starts at column 10 of line 1
		{2, 3, "https://x/out/b.js", 2},
	} {
		seg, ok := sm.lookup(c.line, c.col)
		if !ok || sm.sources[seg.src] != c.src || seg.line != c.origLine {
			t.Errorf("%d:%d = %v %v", c.line, c.col, seg, ok)
		}
	}
	if seg, _ := sm.lookup(0, 0); sm.names[seg.name] != "f" {
		t.Errorf("name %v", seg)
	}
	backwards := `{"version":3,"sections":[{"offset":{"line":2,"column":0},"map":{"version":3,"sources":[],"mappings":""}},
		{"offset":{"line":1,"column":0},"map":{"version":3,"sources":[],"mappings":""}}]}`
	if _, err := parseSourceMap([]byte(backwards), ""); err == nil {
		t.Error("unordered sections: want error")
	}
	// A few bytes must not make the parser allocate a line table for billions of lines or overflow.
	for _, off := range []string{`"line":2000000000,"column":0`, `"line":0,"column":2147483647`} {
		huge := `{"version":3,"sections":[{"offset":{` + off + `},"map":{"version":3,"sources":[],"mappings":"C"}}]}`
		if _, err := parseSourceMap([]byte(huge), ""); err == nil {
			t.Errorf("offset %s: want error", off)
		}
	}
}

func TestResolveAndFilename(t *testing.T) {
	for _, c := range []struct{ base, root, src, abs, file string }{
		{"~/assets/x.js.map", "", "../../src/main.ts", "~/src/main.ts", "src/main.ts"},
		{"https://h/assets/x.js.map", "", "../src/a.ts", "https://h/src/a.ts", "src/a.ts"},
		{"https://h/assets/x.js.map", "", "webpack://app/./src/a.ts", "webpack://app/./src/a.ts", "src/a.ts"},
		{"~/x.js.map", "", "webpack:///./node_modules/react/index.js", "webpack:///./node_modules/react/index.js", "node_modules/react/index.js"},
		{"~/a/x.js.map", "/root/", "b.ts", "~/root/b.ts", "root/b.ts"},
		{"app:///dist/x.js.map", "", "../src/n.ts", "app:///src/n.ts", "src/n.ts"},
	} {
		abs := resolveSource(c.base, c.root, c.src)
		if abs != c.abs || sourceFilename(abs) != c.file {
			t.Errorf("resolve(%q, %q, %q) = %q (%q), want %q (%q)", c.base, c.root, c.src, abs, sourceFilename(abs), c.abs, c.file)
		}
	}
	if !vendorSource("node_modules/react/index.js") || !vendorSource("webpack/bootstrap") || vendorSource("src/a.ts") {
		t.Error("vendorSource")
	}
	got := urlCandidates("https://h.io/assets/a.js?v=1#x")
	want := []string{"https://h.io/assets/a.js?v=1#x", "https://h.io/assets/a.js?v=1", "https://h.io/assets/a.js", "~/assets/a.js?v=1", "~/assets/a.js?v=1", "~/assets/a.js"}
	if !slices.Equal(got, want) {
		t.Errorf("urlCandidates = %q", got)
	}
	if got := urlCandidates("~/a.js.map"); !slices.Equal(got, []string{"~/a.js.map"}) {
		t.Errorf("urlCandidates(~) = %q", got)
	}
}

type testFile struct {
	path, url, typ string
	headers        map[string]string
	data           []byte
}

// testBundle builds an artifact bundle the way sentry-cli does: "SYSB" header, then a zip with manifest.json.
func testBundle(t *testing.T, attrs map[string]string, files ...testFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("SYSB\x02\x00\x00\x00")
	zw := zip.NewWriter(&buf)
	man := map[string]any{}
	for k, v := range attrs {
		man[k] = v
	}
	fm := map[string]any{}
	for _, f := range files {
		fm[f.path] = map[string]any{"url": f.url, "type": f.typ, "headers": f.headers}
		w, _ := zw.Create(f.path)
		_, _ = w.Write(f.data)
	}
	man["files"] = fm
	w, _ := zw.Create("manifest.json")
	_ = json.NewEncoder(w).Encode(man)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReadBundle(t *testing.T) {
	raw := testBundle(t, map[string]string{"debug_id": "b1", "release": "r1", "dist": "d1"},
		testFile{"_/_/a.js", "~/a.js", "minified_source", map[string]string{"debug-id": "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", "Sourcemap": "a.js.map"}, []byte("x")},
		testFile{"_/_/a.js.map", "~/a.js.map", "source_map", map[string]string{"debug-id": "aaaaaaaabbbbccccddddeeeeeeeeeeee"}, []byte(`{"version":3}`)},
		testFile{"_/_/skip", "", "source", nil, nil},
	)
	b, err := readBundle(raw, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	if b.id != "b1" || b.release != "r1" || b.dist != "d1" || len(b.files) != 2 || b.stored != 13 {
		t.Fatalf("bundle %+v", b)
	}
	if f := b.files[0]; f.url != "~/a.js" || f.debugID != id || f.sourcemap != "a.js.map" || f.data != nil {
		t.Errorf("minified %+v", f)
	}
	if f := b.files[1]; f.typ != "source_map" || f.debugID != id || string(f.data) != `{"version":3}` {
		t.Errorf("map %+v", f)
	}
	for _, bad := range [][]byte{[]byte("not a zip"), testBundle(t, nil)} {
		if _, err := readBundle(bad, 1<<20); err == nil {
			t.Error("want error")
		}
	}
}

func TestMapCache(t *testing.T) {
	sm := &sourceMap{contents: []string{strings.Repeat("x", 1000)}}
	c := newMapCache(9 * (sm.size() + 100) / 2) // room for four maps
	c.put("p1-a", "p1", sm)
	c.put("p1-miss", "p1", nil)
	c.put("p2-a", "p2", sm)
	if _, ok := c.get("p1-a"); !ok { // now most recent
		t.Fatal("p1-a missing")
	}
	c.put("p2-b", "p2", sm)
	c.put("p2-c", "p2", sm)
	c.put("p2-d", "p2", sm) // over the cap: evicts the least recently used (p1-miss, then p2-a)
	if _, ok := c.get("p2-a"); ok {
		t.Error("p2-a should be evicted")
	}
	if got, ok := c.get("p1-a"); !ok || got != sm {
		t.Error("p1-a evicted")
	}
	if c.size > c.cap {
		t.Errorf("size %d over cap %d", c.size, c.cap)
	}
	c.put("big", "p1", &sourceMap{contents: []string{strings.Repeat("x", int(c.cap))}})
	if _, ok := c.get("big"); ok {
		t.Error("a map over a quarter of the cap is not cached")
	}
	c.dropProject("p1")
	if _, ok := c.get("p1-a"); ok {
		t.Error("dropProject")
	}
	if _, ok := c.get("p2-c"); !ok {
		t.Error("dropProject dropped another project")
	}
}

func TestReadBundleLimits(t *testing.T) {
	// A zip bomb: two maps of 1 MiB zeros compress to a few KiB each; the budget counts uncompressed bytes.
	zeros := bytes.Repeat([]byte{0}, 1<<20)
	bomb := testBundle(t, nil,
		testFile{"a.map", "~/a.map", "source_map", nil, zeros},
		testFile{"b.map", "~/b.map", "source_map", nil, zeros})
	if len(bomb) > 64<<10 {
		t.Fatalf("bomb is %d bytes", len(bomb))
	}
	if _, err := readBundle(bomb, 3<<20/2); err != errBundleBudget {
		t.Errorf("over budget: %v", err)
	}
	if b, err := readBundle(bomb, 2<<20); err != nil || b.stored != 2<<20 {
		t.Errorf("within budget: %v", err)
	}
	files := make([]testFile, maxBundleFiles+1)
	for i := range files {
		files[i] = testFile{fmt.Sprintf("f%d", i), fmt.Sprintf("~/f%d.js", i), "source", nil, nil}
	}
	if _, err := readBundle(testBundle(t, nil, files...), 1<<20); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("too many files: %v", err)
	}
}
