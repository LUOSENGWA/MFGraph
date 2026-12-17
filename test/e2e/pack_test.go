//go:build e2e

package e2e

import (
	"database/sql"
	"io"
	"strings"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
)

// The threshold is inclusive. The oversized file must keep its own extent.
func TestPackedContent(t *testing.T) { testPackedContent(t, newEnv(t)) }

func TestReusedPackSlices(t *testing.T) {
	e := newEnv(t)
	c := start(t, e).client(tokenA)
	ws := c.createWorkspace(c.createProject("reuse").ProjectId)
	id := ws.WorkspaceId
	br := c.mainBranch(ws)
	// In digest order the two new files have the same packed bytes as the first file.
	first := c.commit(id, br.BranchId, br.Generation, put("pair", c.upload(id, "xy")))
	second := c.commit(id, br.BranchId, first.Generation, put("x", c.upload(id, "x")), put("y", c.upload(id, "y")))
	db, err := sql.Open("mysql", e["MFGRAPH_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var packs, chunks int
	err = db.QueryRow(`SELECT COUNT(DISTINCT p.pack_id), COUNT(c.chunk_hash)
 FROM packs p JOIN chunks c USING(workspace_id,pack_id)
 JOIN blob_extents x ON x.workspace_id=p.workspace_id AND x.storage_key=p.storage_key
 AND x.blob_hash=c.chunk_hash AND x.offset_bytes=c.offset_bytes AND x.length_bytes=c.length_bytes
 WHERE p.workspace_id=?`, id).Scan(&packs, &chunks)
	if err != nil || packs != 1 || chunks != 3 {
		t.Fatalf("expected one pack with three indexed slices, got %d packs, %d chunks: %v", packs, chunks, err)
	}
	for path, want := range map[string]string{"pair": "xy", "x": "x", "y": "y"} {
		if r := c.file(second.SnapshotId, path, nil); r.status != 200 || string(r.body) != want {
			t.Fatalf("%s: status %d, body %q", path, r.status, r.body)
		}
	}
}

func testPackedContent(t *testing.T, e env) {
	s := start(t, e)
	c := s.client(tokenA)
	ws := c.createWorkspace(c.createProject("pack").ProjectId)
	br := c.mainBranch(ws)
	small := strings.Repeat("x", 1024)
	edge := strings.Repeat("y", 1<<20)
	whole := strings.Repeat("z", 64<<20)
	var staged gen.StagedObject
	response := c.do("PUT", "/api/v1/objects/"+ws.WorkspaceId, io.NopCloser(strings.NewReader(small)), map[string]string{"Content-Type": "application/octet-stream"})
	c.expect(response, "unknown length", 201, &staged)
	a, b, d := staged.Hash, c.upload(ws.WorkspaceId, edge), c.upload(ws.WorkspaceId, whole)
	snap := c.commit(ws.WorkspaceId, br.BranchId, br.Generation, put("small", a), put("edge", b), put("big", d))
	db, err := sql.Open("mysql", e["MFGRAPH_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var objects, count, packed, large int
	err = db.QueryRow(`SELECT COUNT(DISTINCT x.storage_key), COUNT(*),
 SUM(IF(b.chunking='pack' AND c.chunk_hash IS NOT NULL,1,0)), SUM(IF(b.chunking='whole' AND x.length_bytes=67108864,1,0))
 FROM blob_extents x JOIN blobs b USING(workspace_id,blob_hash)
 LEFT JOIN packs p ON p.workspace_id=x.workspace_id AND p.storage_key=x.storage_key
 LEFT JOIN chunks c ON c.workspace_id=x.workspace_id AND c.pack_id=p.pack_id AND c.chunk_hash=x.blob_hash AND c.offset_bytes=x.offset_bytes
 WHERE x.workspace_id=?`, ws.WorkspaceId).Scan(&objects, &count, &packed, &large)
	if err != nil || objects != 2 || count != 3 || packed != 2 || large != 1 {
		t.Fatalf("layout: %d %d %d %d %v", objects, count, packed, large, err)
	}
	s.stop()
	c = start(t, e).client(tokenA)
	for path, hash := range map[string]string{"small": a, "edge": b, "big": d} {
		r := c.file(snap.SnapshotId, path, nil)
		if r.status != 200 || sha(string(r.body)) != hash || r.header.Get("ETag") != "\""+hash+"\"" {
			t.Fatalf("%s after restart: %d, %d bytes", path, r.status, len(r.body))
		}
	}
	r := c.file(snap.SnapshotId, "small", map[string]string{"Range": "bytes=1022-2047"})
	if r.status != 206 || string(r.body) != "xx" {
		t.Fatalf("pack boundary: %d %d", r.status, len(r.body))
	}
	if c.upload(ws.WorkspaceId, small) != a {
		t.Fatal("identity changed")
	}
	if _, err := db.Exec("DELETE FROM blob_extents WHERE workspace_id=? AND blob_hash=?", ws.WorkspaceId, strings.TrimPrefix(a, "sha256:")); err != nil {
		t.Fatal(err)
	}
	if r := c.file(snap.SnapshotId, "small", nil); r.status != 410 {
		t.Fatalf("stale loose object exposed: %d", r.status)
	}
}
