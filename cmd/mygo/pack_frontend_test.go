package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/egoist/mygo/frontendpack"
)

func TestPackedFrontend(t *testing.T) {
	root, work := t.TempDir(), t.TempDir()
	dist := filepath.Join(root, "dist")
	if err := os.MkdirAll(filepath.Join(dist, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"index.html":       "Hello",
		"empty":            "",
		"assets/药.svg":     "<svg/>",
		"assets/copy.svg":  "<svg/>",
		"assets/large.js":  strings.Repeat("z", 300000),
		"assets/other.css": "body{}",
	}
	for i := range 7 {
		files[fmt.Sprintf("assets/%d.js", i)] = strings.Repeat(fmt.Sprint(i), 200000)
	}
	var names []string
	for name, body := range files {
		names = append(names, name)
		if err := os.WriteFile(filepath.Join(dist, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	c := &Config{root: root, FrontendDist: "dist"}
	plain, err := frontendFiles(c, root, work)
	if err != nil || len(plain) != len(files)+1 {
		t.Fatalf("plain overlay: %d entries, %v", len(plain), err)
	}
	c.FrontendCompression = true
	overlay, err := frontendFiles(c, root, work)
	if err != nil {
		t.Fatal(err)
	}
	packed := fstest.MapFS{}
	for key, src := range overlay {
		if key == filepath.Join(root, frontendGenFile) {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		packed[filepath.Base(key)] = &fstest.MapFile{Data: data}
	}
	fsys, err := frontendpack.Open(packed)
	if err != nil {
		t.Fatal(err)
	}
	if err := fstest.TestFS(fsys, names...); err != nil {
		t.Fatal(err)
	}
	handler := http.FileServerFS(fsys)
	for url, want := range map[string]string{"/": "Hello", "/assets/药.svg": "<svg/>", "/assets/large.js": files["assets/large.js"]} {
		req := httptest.NewRequest("GET", url, nil)
		req.Header.Set("Range", "bytes=1-3")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 206 || w.Body.String() != want[1:4] {
			t.Fatalf("range %s: got %d, %d bytes", url, w.Code, w.Body.Len())
		}
	}
	for name, want := range files {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := fs.ReadFile(fsys, name)
			if err != nil || !bytes.Equal(got, []byte(want)) {
				t.Fatalf("read %s: %v, got %d bytes", name, err, len(got))
			}
		})
	}
}
