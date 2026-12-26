package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecentGlobalSortAndPagination(t *testing.T) {
	handler, root := newTestServerWithAuth(t, "admin-pass")
	cookies := loginTestUser(t, handler, "admin", "admin-pass")
	store := newRecentStore(filepath.Join(root, metadataDirectoryName), newPathResolver(root, ""), 1024)
	const count = 213
	var entries []recentEntry
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("file%d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), make([]byte, count-i), 0o600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, recentEntry{Name: name, Path: name, UploadedAt: time.Unix(int64(i), 0)})
	}
	// Adding a new entry must not truncate older records. Missing files are skipped.
	if err := writeJSONFileAtomic(store.filePath, entries, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.add(recentEntry{Name: "missing", Path: "missing"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uploadedAt", "size", "name"} {
		for _, direction := range []string{"asc", "desc"} {
			t.Run(key+"/"+direction, func(t *testing.T) {
				query := url.Values{"sort": {key}, "direction": {direction}}
				seen := 0
				for {
					res := doJSONRequest(t, handler, http.MethodGet, "/api/recent?"+query.Encode(), nil, cookies)
					var page recentPage
					if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &page) != nil {
						t.Fatalf("unexpected response: %s", res.Body.String())
					}
					if len(page.Entries) != min(recentPageSize, count-seen) {
						t.Fatalf("unexpected page length %d at %d", len(page.Entries), seen)
					}
					for _, entry := range page.Entries {
						index := seen
						if (direction == "desc") != (key == "size") {
							index = count - 1 - seen
						}
						if entry.Path != entries[index].Path {
							t.Fatalf("at %d got %s, want %s", seen, entry.Path, entries[index].Path)
						}
						seen++
					}
					if page.Next == "" {
						break
					}
					if seen >= count {
						t.Fatal("unexpected cursor on last page")
					}
					query.Set("after", page.Next)
				}
				if seen != count {
					t.Fatalf("got %d entries, want %d", seen, count)
				}
			})
		}
	}
	for query, want := range map[string]int{"sort=unknown": 400, "direction=bad": 400, "after=gone": 409} {
		res := doJSONRequest(t, handler, http.MethodGet, "/api/recent?"+query, nil, cookies)
		if res.Code != want {
			t.Fatalf("%s: got %d, want %d", query, res.Code, want)
		}
	}
}

func TestRecentPageTiesAndScopedCursor(t *testing.T) {
	root := t.TempDir()
	store := newRecentStore(t.TempDir(), newPathResolver(root, ""), 1024)
	var entries []recentEntry
	for i := 0; i <= recentPageSize; i++ {
		dir := fmt.Sprintf("alice/%02d", i)
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		name := dir + "/same.txt"
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, recentEntry{Name: "same.txt", Path: name, UploadedBy: "alice"})
	}
	entries = append(entries, entries[recentPageSize-1])
	if err := writeJSONFileAtomic(store.filePath, entries, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uploadedAt", "size", "name"} {
		first, err := store.list("alice", false, key, "desc", "")
		if err != nil || len(first.Entries) != recentPageSize || first.Next != "49/same.txt" {
			t.Fatalf("%s first page: next=%q err=%v", key, first.Next, err)
		}
		last, err := store.list("alice", false, key, "desc", first.Next)
		if err != nil || last.Next != "" || len(last.Entries) != 1 ||
			last.Entries[0].Path != "50/same.txt" || last.Entries[0].UploadedBy != "" {
			t.Fatalf("%s last page: %+v err=%v", key, last, err)
		}
	}
}
