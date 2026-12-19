//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
)

func TestResumableUpload(t *testing.T)            { testResumable(t, "posix", "small") }
func TestStandaloneS3Resumable(t *testing.T)      { testResumable(t, "s3", "small") }
func TestStandaloneS3RelayResumable(t *testing.T) { testResumable(t, "s3-relay", "small") }
func TestLargeResumableUpload(t *testing.T) {
	if os.Getenv("MFGRAPH_E2E_LARGE_RESUME") != "1" {
		t.Skip("set MFGRAPH_E2E_LARGE_RESUME=1 to stream 1 GiB")
	}
	testResumable(t, "posix", "large")
}

func TestStandaloneS3Segmented(t *testing.T) { pairedLayouts(t, "s3") }
func TestPOSIXSegmented(t *testing.T)        { pairedLayouts(t, "posix") }
func pairedLayouts(t *testing.T, backend string) {
	for _, layout := range []string{"fixed", "whole"} {
		t.Run(layout, func(t *testing.T) { testResumable(t, backend, layout) })
	}
}

func testResumable(t *testing.T, backend, scenario string) {
	e := newEnv(t)
	if backend != "posix" {
		useS3(t, e)
	}
	if backend == "s3-relay" {
		target, err := url.Parse(e["MFGRAPH_S3_ENDPOINT"])
		if err != nil {
			t.Fatal(err)
		}
		upstream := httputil.NewSingleHostReverseProxy(target)
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusNotImplemented)
				io.WriteString(w, "<Error><Code>NotImplemented</Code></Error>")
				return
			}
			upstream.ServeHTTP(w, r)
		}))
		t.Cleanup(gateway.Close)
		e["MFGRAPH_S3_ENDPOINT"] = gateway.URL
	}

	s := start(t, e)
	c := s.client(tokenA)
	sd := seed(t, c)
	ws := sd.ws.WorkspaceId
	size, partSize := int64(5<<20)+3, int64(5<<20)
	paired := scenario == "fixed" || scenario == "whole"
	if paired {
		size, partSize = 128<<20, 8<<20
	}
	if scenario == "large" {
		size, partSize = 1<<30, 16<<20
	}
	contents := func(n int) string {
		return strings.Repeat(string(byte('A'+(n-1)%26)), int(min(partSize, size-int64(n-1)*partSize)))
	}
	total := int((size + partSize - 1) / partSize)
	h := sha256.New()
	for n := 1; n <= total; n++ {
		io.WriteString(h, contents(n))
	}
	expected := fmt.Sprintf("sha256:%x", h.Sum(nil))
	startBody := map[string]any{"path": "video.bin", "size_bytes": size, "part_size_bytes": partSize, "checksum_sha256": expected}
	if paired {
		startBody["chunking"] = scenario
	}
	var ticket gen.UploadTicket
	c.expect(c.json("POST", "/api/v1/workspaces/"+ws+"/uploads", startBody, map[string]string{"Idempotency-Key": "init"}), "init", 201, &ticket)
	if ticket.TotalParts != total || ticket.PartSize != partSize || len(ticket.Urls) == 0 {
		t.Fatal("wrong negotiated sizes")
	}
	path := "/api/v1/uploads/" + ticket.UploadId
	putPart := func(link gen.UploadPartURL) gen.PartETag {
		t.Helper()
		var tag string
		if backend == "s3" {
			if !strings.HasPrefix(link.Url, e["MFGRAPH_S3_ENDPOINT"]+"/") {
				t.Fatal("native upload did not issue a URL for this endpoint")
			}
			req, err := http.NewRequestWithContext(context.Background(), "PUT", link.Url, strings.NewReader(contents(link.PartNumber)))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal("presigned PUT failed")
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("S3 part returned %d", resp.StatusCode)
			}
			tag = resp.Header.Get("ETag")
		} else {
			if !strings.HasPrefix(link.Url, path+"/parts?") {
				t.Fatalf("unexpected relay %q", link.Url)
			}
			r := c.do("PUT", link.Url, strings.NewReader(contents(link.PartNumber)), map[string]string{"Content-Type": "application/octet-stream"})
			c.expect(r, "relay part", 200, nil)
			tag = r.header.Get("ETag")
		}
		if tag == "" {
			t.Fatal("part has no ETag")
		}
		return gen.PartETag{PartNumber: link.PartNumber, Etag: tag}
	}
	var active gen.UploadList
	c.expect(c.json("GET", "/api/v1/workspaces/"+ws+"/uploads", nil, nil), "list", 200, &active)
	if len(active.Items) != 1 || active.Items[0].UploadId != ticket.UploadId {
		t.Fatal("wrong session list")
	}
	parts := []gen.PartETag{putPart(ticket.Urls[0])}
	killServer(t, s)
	s = start(t, e)
	c = s.client(tokenA)
	var progress gen.UploadStatus
	c.expect(c.json("GET", path, nil, nil), "status after crash", 200, &progress)
	if len(progress.Uploaded) != 1 || progress.Uploaded[0].PartNumber != 1 || len(progress.Missing) != total-1 {
		t.Fatalf("resume status %+v", progress)
	}
	c.expect(s.client(tokenB).json("GET", path, nil, nil), "another identity", 404, nil)
	var links gen.UploadURLs
	c.expect(c.json("POST", path+"/parts", gen.PartNumbers{PartNumbers: progress.Missing}, nil), "fresh URLs", 200, &links)
	for _, link := range links.Urls {
		parts = append(parts, putPart(link))
	}
	complete := gen.CompleteUploadBody{Parts: parts}
	db, err := sql.Open("mysql", e["MFGRAPH_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if scenario == "small" {
		killDuringCompletion(t, s, db, ws, ticket.UploadId, complete)
		s = start(t, e)
		c = s.client(tokenA)
		var frozen gen.UploadStatus
		c.expect(c.json("GET", path, nil, nil), "after interrupted completion", 200, &frozen)
		if frozen.Status != "completing" || len(frozen.Uploaded) != total || len(frozen.Missing) != 0 {
			t.Fatalf("frozen manifest did not survive restart: %+v", frozen)
		}
		var reserved int64
		if err := db.QueryRow("SELECT reserved_bytes FROM workspace_usage WHERE workspace_id=?", ws).Scan(&reserved); err != nil || reserved != size {
			t.Fatalf("interrupted reservation: %d, %v", reserved, err)
		}
	}
	var receipt gen.UploadReceipt
	c.expect(c.json("POST", path+"/complete", complete, nil), "complete", 200, &receipt)
	if receipt.ContentHash != expected || !receipt.Staged || receipt.SizeBytes != size {
		t.Fatal("incorrect staged identity or size")
	}
	killServer(t, s)
	s = start(t, e)
	c = s.client(tokenA)
	var replay gen.UploadReceipt
	c.expect(c.json("POST", path+"/complete", complete, nil), "replay after restart", 200, &replay)
	if replay != receipt {
		t.Fatal("completed receipt changed on replay")
	}
	var used, reserved int64
	var head string
	if err := db.QueryRow("SELECT used_bytes,reserved_bytes FROM workspace_usage WHERE workspace_id=?", ws).Scan(&used, &reserved); err != nil || used != size+int64(len(contentA+contentB)) || reserved != 0 {
		t.Fatalf("ledger %d/%d %v", used, reserved, err)
	}
	if err := db.QueryRow("SELECT head_snapshot_id FROM branches WHERE branch_id=?", sd.branch.BranchId).Scan(&head); err != nil || head != sd.first.SnapshotId {
		t.Fatalf("upload moved the branch %q %v", head, err)
	}
	commit := c.commit(ws, sd.branch.BranchId, sd.first.Generation, put("video.bin", receipt.ContentHash))
	r := c.file(commit.SnapshotId, "video.bin", map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", partSize-1, partSize)})
	if r.status != 206 || string(r.body) != "AB" {
		t.Fatalf("range over resumed boundary: %d %q", r.status, r.body)
	}
	if paired {
		var distinct int
		if err := db.QueryRow("SELECT COUNT(DISTINCT storage_key) FROM blob_extents WHERE workspace_id=? AND blob_hash=?", ws, strings.TrimPrefix(expected, "sha256:")).Scan(&distinct); err != nil {
			t.Fatal(err)
		}
		want := 1
		if scenario == "fixed" {
			want = 16
		}
		if distinct != want {
			t.Fatal(scenario, distinct)
		}
		file := c.file(commit.SnapshotId, "video.bin", nil)
		if file.status != 200 || int64(len(file.body)) != size || fmt.Sprintf("sha256:%x", sha256.Sum256(file.body)) != expected {
			t.Fatal(file.status, len(file.body))
		}
		t.Logf("%s %s bytes=%d keys=%d hash=%s", backend, scenario, size, distinct, expected)
	}
}

func TestStandaloneS3PartVersions(t *testing.T) {
	e := newEnv(t)
	store := useS3(t, e)
	// Fail the server-side copy after freezing the real manifest. Recovery
	// must use the pinned version until that specific version disappears.
	target, err := url.Parse(e["MFGRAPH_S3_ENDPOINT"])
	if err != nil {
		t.Fatal(err)
	}
	var failCopy atomic.Bool
	upstream := httputil.NewSingleHostReverseProxy(target)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failCopy.Load() && r.Header.Get("X-Amz-Copy-Source") != "" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
			return
		}
		upstream.ServeHTTP(w, r)
	}))
	t.Cleanup(gateway.Close)
	e["MFGRAPH_S3_ENDPOINT"] = gateway.URL
	c := start(t, e).client(tokenA)
	ws := c.createWorkspace(c.createProject("part versions").ProjectId)
	bucket := e["MFGRAPH_S3_BUCKET"]
	for i, scenario := range []string{"same-etag", "frozen-missing", "frozen-replaced", "lost-at-retry"} {
		t.Run(scenario, func(t *testing.T) {
			c := *c
			c.t = t
			var ticket gen.UploadTicket
			c.expect(c.json("POST", "/api/v1/workspaces/"+ws.WorkspaceId+"/uploads", map[string]any{"path": scenario, "size_bytes": 3}, nil), "init", 201, &ticket)
			path := "/api/v1/uploads/" + ticket.UploadId
			put := func(data string) string {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), "PUT", ticket.Urls[0].Url, strings.NewReader(data))
				if err != nil {
					t.Fatal("invalid part URL")
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal("part transfer failed")
				}
				resp.Body.Close()
				if resp.StatusCode != 200 || resp.Header.Get("X-Amz-Version-Id") == "" {
					t.Fatalf("expected versioned PUT: %d", resp.StatusCode)
				}
				return resp.Header.Get("X-Amz-Version-Id")
			}
			status := func() gen.UploadStatus {
				t.Helper()
				var st gen.UploadStatus
				c.expect(c.json("GET", path, nil, nil), "status", 200, &st)
				return st
			}
			data := fmt.Sprintf("v%02d", i)
			first := put(data)
			st := status()
			if st.VerifiedBytes != 3 || len(st.Uploaded) != 1 {
				t.Fatal(st)
			}
			body := gen.CompleteUploadBody{Parts: []gen.PartETag{{PartNumber: 1, Etag: st.Uploaded[0].Etag}}}
			if scenario != "same-etag" {
				failCopy.Store(true)
				failed := c.json("POST", path+"/complete", body, nil)
				failCopy.Store(false)
				c.expect(failed, "copy failure", 503, nil)
			}
			if scenario == "frozen-replaced" {
				put("xyz")
				if now := status(); now.Status != "completing" || len(now.Uploaded) != 1 || now.Uploaded[0].Etag != st.Uploaded[0].Etag {
					t.Fatal("lost the frozen version", now)
				}
			} else {
				if scenario == "same-etag" {
					if second := put(data); second == first {
						t.Fatal("expected a second version")
					}
				}
				var key string
				for obj := range store.ListObjectsIter(t.Context(), bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
					if obj.Err != nil {
						t.Fatal(obj.Err)
					}
					if obj.VersionID == first {
						key = obj.Key
					}
				}
				if key == "" {
					t.Fatal("part not found")
				}
				if err := store.RemoveObject(t.Context(), bucket, key, minio.RemoveObjectOptions{VersionID: first}); err != nil {
					t.Fatal(err)
				}
				if scenario == "lost-at-retry" {
					c.expect(c.json("POST", path+"/complete", body, nil), "lost frozen part", 409, nil)
				}
				if scenario != "same-etag" {
					now := status()
					if now.Status != "uploading" || now.VerifiedBytes != 0 || len(now.Missing) != 1 || now.Missing[0] != 1 {
						t.Fatal("lost frozen version was not repairable", now)
					}
					put(data)
				}
			}
			var receipt gen.UploadReceipt
			c.expect(c.json("POST", path+"/complete", body, nil), "complete replacement", 200, &receipt)
			if receipt.ContentHash != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(data))) {
				t.Fatal("bad replacement digest")
			}
		})
	}
}

func TestSessionExpiryAndAbort(t *testing.T) {
	e := newEnv(t)
	e["MFGRAPH_UPLOAD_SESSION_TTL"] = "3s"
	s := start(t, e)
	c := s.client(tokenA)
	sd := seed(t, c)
	init := func() string {
		var u gen.UploadTicket
		c.expect(c.json("POST", "/api/v1/workspaces/"+sd.ws.WorkspaceId+"/uploads", map[string]any{"path": "pending", "size_bytes": 3}, nil), "init", 201, &u)
		return "/api/v1/uploads/" + u.UploadId
	}
	path := init()
	c.expect(c.json("DELETE", path, nil, nil), "abort", 204, nil)
	c.expect(c.json("DELETE", path, nil, nil), "repeat abort", 204, nil)
	path = init()
	for deadline := time.Now().Add(8 * time.Second); ; {
		r := c.json("GET", path, nil, nil)
		if r.status == 410 && r.code() == "upload_expired" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never expired: %d %s", r.status, r.body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	db, err := sql.Open("mysql", e["MFGRAPH_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reserved int64
	if err := db.QueryRow("SELECT reserved_bytes FROM workspace_usage WHERE workspace_id=?", sd.ws.WorkspaceId).Scan(&reserved); err != nil || reserved != 0 {
		t.Fatalf("after expiry: reserved=%d %v", reserved, err)
	}
}
