package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func holdRequest(t *testing.T, pattern string) (func(string, string) int, func()) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	h := limitWork(Options{UploadConcurrency: 1, TreeConcurrency: 1})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			close(entered)
			<-release
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	call := func(path, pattern string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.Pattern = pattern
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	done := make(chan struct{})
	go func() { defer close(done); call("/hold", pattern) }()
	<-entered
	return call, func() { close(release); <-done }
}

func TestUploadProgressSharesTheVerificationBudget(t *testing.T) {
	const status = "GET " + apiBase + "/uploads/{upload_id}"
	call, release := holdRequest(t, status)
	probe := call("/other", status)
	finish := call("/complete", "POST "+apiBase+"/uploads/{upload_id}/complete")
	usage := call("/usage", "GET "+apiBase+"/workspaces/{workspace_id}/usage")
	release()
	if probe != 429 || finish != 429 || usage != 204 || call("/again", status) != 204 {
		t.Fatalf("progress=%d complete=%d usage=%d", probe, finish, usage)
	}
}

func TestTreeCapacityLeavesHealthAndUploadsAvailable(t *testing.T) {
	call, release := holdRequest(t, "GET "+apiBase+"/snapshots/{snapshot_id}/tree")
	tree := call("/other", "POST "+apiBase+"/workspaces/{workspace_id}/commits")
	snapshot := call("/snapshot", "POST "+apiBase+"/workspaces/{workspace_id}/snapshots")
	upload := call("/upload", "PUT "+apiBase+"/objects/{workspace_id}")
	ready := call("/readyz", "GET /readyz")
	release()
	if tree != 429 || snapshot != 429 || upload != 204 || ready != 204 {
		t.Fatalf("concurrent tree=%d snapshot=%d upload=%d ready=%d", tree, snapshot, upload, ready)
	}
	if got := call("/again", "GET "+apiBase+"/snapshots/{snapshot_id}/diff"); got != 204 {
		t.Fatalf("slot was not released: %d", got)
	}
}
