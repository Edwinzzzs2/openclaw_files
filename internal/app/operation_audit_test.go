package app

import (
	"archive/zip"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOperationAudit(t *testing.T) {
	handler, root := newTestServerWithAuth(t, "admin-pass")
	admin := loginTestUser(t, handler, "admin", "admin-pass")
	created := doJSONRequest(t, handler, "POST", "/api/admin/users", map[string]string{
		"username": "alice", "password": "alice-pass", "rootPath": "alice", "role": "user",
	}, admin)
	if created.Code != 201 {
		t.Fatal(created.Body.String())
	}
	alice := loginTestUser(t, handler, "alice", "alice-pass")
	post := func(endpoint string, data map[string]any, want int) {
		t.Helper()
		res := doJSONRequest(t, handler, "POST", "/api/"+endpoint, data, alice)
		if res.Code != want {
			t.Fatalf("%s: %d %s", endpoint, res.Code, res.Body.String())
		}
	}
	post("folders", map[string]any{"name": "docs"}, 201)
	post("uploads", map[string]any{"name": "a.txt", "size": 0}, 201)
	post("selection/rename", map[string]any{"path": "a.txt", "name": "docs"}, 409)
	post("selection/rename", map[string]any{"path": "a.txt", "name": "b.txt"}, 200)
	post("selection/move", map[string]any{"paths": []string{"b.txt"}, "destination": "docs"}, 200)

	file, err := os.Create(filepath.Join(root, "alice", "sample.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(file)
	if _, err := z.Create("a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	post("selection/extract", map[string]any{"path": "sample.zip"}, 201)
	post("selection/delete", map[string]any{"paths": []string{"docs", "sample.zip"}}, 200)
	const endpoint = "/api/admin/operation-audit"
	for _, cookies := range [][]*http.Cookie{nil, alice} {
		res := doJSONRequest(t, handler, "GET", endpoint, nil, cookies)
		if res.Code != 401 && res.Code != 403 {
			t.Fatalf("audit exposed: %d", res.Code)
		}
	}
	read := func(url string) []downloadAuditRecord {
		t.Helper()
		res := doJSONRequest(t, handler, "GET", url, nil, admin)
		var page struct{ Records []downloadAuditRecord }
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &page) != nil {
			t.Fatal(res.Body.String())
		}
		return page.Records
	}
	got := read(endpoint + "?username=alice")
	want := []string{"delete", "extract", "move", "rename", "rename", "upload", "mkdir"}
	if len(got) != len(want) {
		t.Fatalf("unexpected records: %+v", got)
	}
	for i, action := range want {
		if got[i].Action != action || got[i].Username != "alice" || got[i].FinishedAt.IsZero() || (i != 4 && got[i].Status != "complete") {
			t.Fatalf("unexpected record: %+v", got[i])
		}
	}
	if len(got[0].Paths) != 2 || got[1].Destination != "sample" || got[2].Destination != "docs" ||
		got[3].Paths[0] != "a.txt" || got[3].Destination != "b.txt" || got[4].Status != "failed" || got[4].HTTPStatus != 409 {
		t.Fatalf("incorrect paths or results: %+v", got)
	}
	if len(read("/api/admin/download-audit")) != 0 || len(read(endpoint+"?status=failed")) != 1 {
		t.Fatal("incorrect audit filtering")
	}
}

func TestLegacyDownloadInOperationAudit(t *testing.T) {
	handler, root := newTestServerWithAuth(t, "admin-pass")
	store := newDownloadAuditStore(filepath.Join(root, metadataDirectoryName))
	if err := store.append(downloadAuditRecord{
		Username: "alice", Kind: "file", Name: "old.txt", Status: "complete", StartedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	admin := loginTestUser(t, handler, "admin", "admin-pass")
	for _, route := range []string{"operation-audit", "download-audit"} {
		res := doJSONRequest(t, handler, "GET", "/api/admin/"+route, nil, admin)
		var page struct{ Records []downloadAuditRecord }
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || len(page.Records) != 1 ||
			page.Records[0].Action != "download" || page.Records[0].Name != "old.txt" {
			t.Fatalf("legacy record missing from %s: %s", route, res.Body.String())
		}
	}
}
