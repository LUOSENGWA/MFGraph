//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

// A14-A18 exercise real transactions over the private socket.
func TestModuleProjectHistory(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	c := defaultClaims(projP)
	a, ba := s.workspace(c)
	b, bb := s.workspace(c)
	save := func(ws, br string, gen int, body string) string {
		h := s.upload(c, ws, body)
		r, id := s.commit(c, ws, br, gen, "", putChange("data", h))
		s.expect(r, "commit", 201, nil)
		return id
	}
	sa, sb := save(a, ba, 1, "old a"), save(b, bb, 1, "old b")
	p := "/projects/" + projP
	var first, second gen.ProjectCommit
	req := map[string]any{"entries": []map[string]string{{"workspace_id": a, "snapshot_id": sa}, {"workspace_id": b, "snapshot_id": sb}}, "message": "first", "expected_generation": 0}
	s.expect(s.json(c, "POST", p+"/commits", req), "record", 201, &first)
	s.expect(s.json(defaultClaims(projQ), "GET", p+"/commits/"+first.ProjectCommitId, nil), "hidden", 404, nil)
	var pin gen.Pin
	s.expect(s.json(c, "POST", "/snapshots/"+sa+"/pin", map[string]string{"reason": "example"}), "pin", 201, &pin)
	var pins gen.PinList
	s.expect(s.json(c, "GET", "/snapshots/"+sa+"/pins", nil), "pins", 200, &pins)
	if len(pins.Items) != 1 {
		t.Fatal(pins)
	}
	other := c
	other.actor = "reviewer"
	s.expect(s.json(other, "DELETE", "/pins/"+pin.PinId, nil), "another writer", 403, nil)
	s.expect(s.json(defaultClaims(projQ), "GET", "/snapshots/"+sa+"/pins", nil), "foreign pin", 404, nil)
	s.expect(s.do(other, "DELETE", modBase+"/pins/"+pin.PinId, nil, map[string]string{modPrefix + "MFGraph-Capabilities": "read,write,admin"}), "admin unpin", 204, nil)
	s.expect(s.json(c, "DELETE", "/pins/"+pin.PinId, nil), "unpin replay", 204, nil)
	newer := save(a, ba, 2, "new a")
	save(b, bb, 2, "new b")
	ch := make(chan response, 2)
	for i := 0; i < 2; i++ {
		go func() {
			ch <- s.json(c, "POST", p+"/commits", map[string]any{"auto_heads": true, "expected_generation": 1, "message": "next"})
		}()
	}
	ok, conflict := <-ch, <-ch
	if ok.status != 201 {
		ok, conflict = conflict, ok
	}
	s.expect(ok, "CAS", 201, &second)
	s.expect(conflict, "CAS loser", 409, nil)
	if conflict.code() != "project_ref_conflict" {
		t.Fatal(conflict.code())
	}
	if second.AsOfEventSeq == nil || *second.AsOfEventSeq <= 0 || second.Consistency != "observed" || second.ParentCommitId == nil || *second.ParentCommitId != first.ProjectCommitId || len(second.Entries) != 2 {
		t.Fatal(second)
	}
	var diff gen.ProjectDiff
	s.expect(s.json(c, "GET", p+"/diff?from="+first.ProjectCommitId+"&to="+second.ProjectCommitId+"&limit=1", nil), "diff", 200, &diff)
	if diff.Changed != 2 || !diff.Truncated || len(diff.Items) != 2 {
		t.Fatalf("diff %+v", diff)
	}
	var l gen.LeaseCredential
	s.expect(s.json(c, "POST", "/workspaces/"+b+"/locks", map[string]any{"mode": "exclusive", "path_prefix": "data", "holder_instance_id": "other"}), "lock", 201, &l)
	body := map[string]any{"project_commit_id": first.ProjectCommitId}
	data, _ := json.Marshal(body)
	restore := func(grant string) response {
		return s.do(c, "POST", modBase+p+"/restore", bytes.NewReader(data), map[string]string{"Content-Type": "application/json", modPrefix + "MFGraph-Capabilities": grant, "Idempotency-Key": "history-operation"})
	}
	s.expect(restore("read"), "unauthorized", 403, nil)
	s.expect(s.json(c, "POST", p+"/restore", map[string]any{"project_commit_id": first.ProjectCommitId, "workspaces": nil}), "null selection", 400, nil)
	s.expect(s.json(c, "GET", p, nil), "host project", 404, nil)
	s.expect(s.json(c, "GET", "/projects", nil), "host projects", 404, nil)
	s.expect(s.json(c, "POST", p+"/restore", map[string]any{"project_commit_id": first.ProjectCommitId, "workspaces": []string{a, projQ}}), "invalid selection", 404, nil)
	var count int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM project_restore_operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("operation leaked", count, err)
	}
	var op gen.RestoreOperation
	s.expect(restore("read,write"), "partial", 200, &op)
	if op.Status != "partial" || len(op.Entries) != 2 {
		t.Fatalf("restore %+v", op)
	}
	done, failed := op.Entries[0], op.Entries[1]
	if done.WorkspaceId != a {
		done, failed = failed, done
	}
	if done.RestoredSnapshotId == nil || done.PreRestoreSnapshotId == nil || failed.ErrorCode == nil || *failed.ErrorCode != "lock_conflict" {
		t.Fatalf("entries %+v", op.Entries)
	}
	var pre gen.Snapshot
	s.expect(s.json(c, "GET", "/snapshots/"+*done.PreRestoreSnapshotId, nil), "pre", 200, &pre)
	if pre.TriggerKind != "pre_restore" || len(pre.ParentIds) != 1 || pre.ParentIds[0] != newer {
		t.Fatal(pre)
	}
	path := p + "/restore-operations/" + op.OperationId
	s.expect(restore("read,write"), "replay", 200, &op)
	s.expect(s.json(defaultClaims(projQ), "GET", path, nil), "hidden operation", 404, nil)
	s.expect(s.do(c, "POST", modBase+path+"/retry", nil, map[string]string{modPrefix + "MFGraph-Capabilities": "read"}), "read-only retry", 403, nil)
	s.expect(s.do(c, "DELETE", modBase+"/locks/"+l.LockId, nil, map[string]string{"X-MFGraph-Lock-Id": l.LockId, "X-MFGraph-Fencing-Token": strconv.FormatInt(l.FencingToken, 10)}), "release", 204, nil)
	s.expect(s.json(c, "POST", path+"/retry", nil), "retry", 200, &op)
	s.expect(s.json(c, "GET", path, nil), "operation", 200, &op)
	if op.Status != "completed" || op.Attempt != 2 {
		t.Fatal(op)
	}
	for _, e := range op.Entries {
		if e.WorkspaceId == a && *e.RestoredSnapshotId != *done.RestoredSnapshotId {
			t.Fatal("completed member repeated")
		}
	}
	if err := m.db.QueryRow("SELECT COUNT(*) FROM snapshots WHERE workspace_id=?", a).Scan(&count); err != nil || count != 4 {
		t.Fatal(count, err)
	}
	var history gen.ProjectTimeline
	s.expect(s.json(c, "GET", p+"/timeline?limit=1", nil), "timeline", 200, &history)
	if history.Generation != 2 || *history.HeadCommitId != second.ProjectCommitId || history.NextCursor == nil {
		t.Fatal(history)
	}
	var next gen.ProjectTimeline
	s.expect(s.json(c, "GET", p+"/commits?limit=1&cursor="+*history.NextCursor, nil), "second page", 200, &next)
	if len(next.Items) != 1 || next.Items[0].ProjectCommitId != first.ProjectCommitId || len(next.Items[0].Entries) != 2 || next.Items[0].Entries[0].ObservedAt != nil || next.NextCursor != nil {
		t.Fatal(next)
	}
	body["workspaces"] = []string{a}
	s.expect(s.json(c, "POST", p+"/restore", body), "selected", 200, &op)
	if len(op.Entries) != 1 || op.Entries[0].WorkspaceId != a || op.Status != "completed" {
		t.Fatal(op)
	}
}

func TestStandaloneProjectHistory(t *testing.T) {
	e := newEnv(t)
	s := start(t, e)
	c := s.client(tokenA)
	sd := seed(t, c)
	base := "/api/v1/projects/" + sd.ws.ProjectId
	req := map[string]any{"auto_heads": true, "message": "first", "expected_generation": 0}
	results := make(chan response, 2)
	for range 2 {
		go func() { results <- c.json("POST", base+"/commits", req, nil) }()
	}
	won, lost := <-results, <-results
	if won.status != 201 {
		won, lost = lost, won
	}
	var pc gen.ProjectCommit
	c.expect(won, "initial project CAS", 201, &pc)
	c.expect(lost, "initial project CAS loser", 409, nil)
	if lost.code() != "project_ref_conflict" || pc.Generation == nil || *pc.Generation != 1 || pc.AsOfEventSeq == nil || *pc.AsOfEventSeq == 0 {
		t.Fatal(lost.code(), pc)
	}
	c.commit(sd.ws.WorkspaceId, sd.ws.MainBranchId, 2, put("a.txt", c.upload(sd.ws.WorkspaceId, "changed")))
	foreign := s.client(tokenB)
	foreign.expect(foreign.json("GET", base+"/commits/"+pc.ProjectCommitId, nil, nil), "private commit", 404, nil)
	restore := gen.NewProjectRestore{ProjectCommitId: pc.ProjectCommitId}
	h := map[string]string{"Idempotency-Key": "return-to-project-head"}
	var op gen.RestoreOperation
	c.expect(c.json("POST", base+"/restore", restore, h), "restore", 200, &op)
	if op.Status != "completed" || len(op.Entries) != 1 || op.Entries[0].RestoredSnapshotId == nil || op.Entries[0].PreRestoreSnapshotId == nil {
		t.Fatal(op)
	}
	s.stop()
	c = start(t, e).client(tokenA)
	var replay gen.RestoreOperation
	c.expect(c.json("POST", base+"/restore", restore, h), "replay after restart", 200, &replay)
	b := c.mainBranch(sd.ws)
	if b.Generation != 4 || b.HeadSnapshotId == nil || *b.HeadSnapshotId != *op.Entries[0].RestoredSnapshotId || replay.OperationId != op.OperationId {
		t.Fatal(b, replay)
	}
	for id, want := range map[string]string{*b.HeadSnapshotId: contentA, *op.Entries[0].PreRestoreSnapshotId: "changed"} {
		got := c.file(id, "a.txt", nil)
		c.expect(got, "read restored file", 200, nil)
		if string(got.body) != want {
			t.Fatal("restored wrong contents")
		}
	}
}

// Hold the second workspace fence until the first entry commits, then
// interrupt the process. The new process must use the original selection,
// resume pending work and emit one terminal result.
func TestModuleProjectRestoreCrash(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	c := defaultClaims(projP)
	base := "/projects/" + projP
	for range 2 {
		ws, br := s.workspace(c)
		r, _ := s.commit(c, ws, br, 1, "", putChange("data", s.upload(c, ws, "old")))
		s.expect(r, "seed", 201, nil)
	}
	var pc gen.ProjectCommit
	s.expect(s.json(c, "POST", base+"/commits", map[string]any{"auto_heads": true, "message": "save"}), "capture", 201, &pc)
	if len(pc.Entries) != 2 {
		t.Fatal(pc)
	}
	first, last := pc.Entries[0], pc.Entries[1]
	for _, e := range pc.Entries {
		r, _ := s.commit(c, e.WorkspaceId, *e.BranchId, 2, "", putChange("data", s.upload(c, e.WorkspaceId, "new")))
		s.expect(r, "advance", 201, nil)
	}
	tx, err := m.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var token int64
	if err := tx.QueryRow("SELECT fencing_token FROM workspace_fencing WHERE workspace_id=? FOR UPDATE", last.WorkspaceId).Scan(&token); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(gen.NewProjectRestore{ProjectCommitId: pc.ProjectCommitId})
	if err != nil {
		t.Fatal(err)
	}
	path := modBase + base + "/restore"
	h := map[string]string{"Content-Type": "application/json", "Idempotency-Key": "resume-partial"}
	req, err := http.NewRequest("POST", path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range c.headers() {
		req.Header.Set(k, v)
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	disconnected := make(chan error, 1)
	go func() {
		r, err := s.http.Do(req)
		if r != nil {
			r.Body.Close()
		}
		disconnected <- err
	}()
	var operation, restored string
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		err = m.db.QueryRow("SELECT operation_id,restored_snapshot_id FROM project_restore_entries WHERE workspace_id=? AND status='completed'", first.WorkspaceId).Scan(&operation, &restored)
		if err == nil {
			break
		}
		select {
		case stopped := <-disconnected:
			t.Fatal("request ended before the crash", stopped)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("first entry did not commit", err)
		}
	}
	s.kill()
	if err := <-disconnected; err == nil {
		t.Fatal("expected an interrupted request")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	restarted := m.start(nil)
	var pending, done gen.RestoreOperation
	restarted.expect(restarted.json(c, "GET", base+"/restore-operations/"+operation, nil), "pending", 200, &pending)
	if pending.Status != "pending" || len(pending.Entries) != 2 || pending.Entries[1].Status != "pending" {
		t.Fatal(pending)
	}
	restarted.expect(restarted.do(c, "POST", path, bytes.NewReader(body), h), "resume", 200, &done)
	if done.OperationId != operation || done.Status != "completed" || done.Attempt != 1 || len(done.Entries) != 2 || done.Entries[0].RestoredSnapshotId == nil || *done.Entries[0].RestoredSnapshotId != restored {
		t.Fatal(done)
	}
	for _, e := range done.Entries {
		var generation int
		if err := m.db.QueryRow("SELECT generation FROM branches WHERE branch_id=?", e.BranchId).Scan(&generation); err != nil || generation != 4 {
			t.Fatal("repeated or missing move", generation, err)
		}
	}
	var n int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM outbox_events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	rows := m.waitHostRows("", n, 10*time.Second)
	want := []string{ports.EventSnapshotCreated, ports.EventSnapshotRestored, ports.EventBranchUpdated, ports.EventSnapshotCreated, ports.EventSnapshotRestored, ports.EventBranchUpdated, ports.EventProjectRestoreCompleted}
	if len(rows) < len(want) {
		t.Fatal(kindsOf(rows))
	}
	for i, row := range rows[len(rows)-len(want):] {
		if row.kind != want[i] {
			t.Fatalf("unexpected restore order: %v", kindsOf(rows))
		}
	}
	data := rows[len(rows)-1].env["data"].(map[string]any)
	if data["operation_id"] != operation || data["status"] != "completed" || data["counts"].(map[string]any)["completed"] != float64(2) {
		t.Fatal(data)
	}
}

// An absent S3 binding must not hide project metadata or block a POSIX
// member. Once the original binding is restored, only the S3 head moves.
func TestStandaloneS3ProjectRestore(t *testing.T) {
	e := newEnv(t)
	local := start(t, e)
	a := seed(t, local.client(tokenA))
	local.stop()
	useS3(t, e)
	mixed := start(t, e)
	c := mixed.client(tokenA)
	b := c.createWorkspace(a.ws.ProjectId)
	c.commit(b.WorkspaceId, b.MainBranchId, 1, put("a.txt", c.upload(b.WorkspaceId, "remote")))
	base := "/api/v1/projects/" + a.ws.ProjectId
	var pc gen.ProjectCommit
	c.expect(c.json("POST", base+"/commits", map[string]any{"auto_heads": true, "message": "both"}, nil), "mixed project", 201, &pc)
	for _, w := range []gen.Workspace{a.ws, b} {
		c.commit(w.WorkspaceId, w.MainBranchId, 2, put("a.txt", c.upload(w.WorkspaceId, "new")))
	}
	mixed.stop()

	endpoint, bucket := e["MFGRAPH_S3_ENDPOINT"], e["MFGRAPH_S3_BUCKET"]
	e["MFGRAPH_BLOB_BACKEND"] = "posix"
	delete(e, "MFGRAPH_S3_ENDPOINT")
	delete(e, "MFGRAPH_S3_BUCKET")
	limited := start(t, e)
	c = limited.client(tokenA)
	var op gen.RestoreOperation
	c.expect(c.json("POST", base+"/restore", gen.NewProjectRestore{ProjectCommitId: pc.ProjectCommitId}, nil), "degraded restore", 200, &op)
	if op.Status != "partial" || len(op.Entries) != 2 {
		t.Fatal(op)
	}
	for _, v := range op.Entries {
		if v.WorkspaceId == b.WorkspaceId && (v.Status != "failed" || v.ErrorCode == nil || *v.ErrorCode != "storage_unavailable") {
			t.Fatal(v)
		}
	}
	path := base + "/restore-operations/" + op.OperationId
	c.expect(c.json("GET", path, nil, nil), "degraded status", 200, nil)
	before := c.mainBranch(a.ws)
	if before.Generation != 4 {
		t.Fatal(before)
	}
	limited.stop()

	e["MFGRAPH_S3_ENDPOINT"], e["MFGRAPH_S3_BUCKET"] = endpoint, bucket
	c = start(t, e).client(tokenA)
	var done gen.RestoreOperation
	c.expect(c.json("POST", path+"/retry", nil, map[string]string{"Idempotency-Key": "binding-restored"}), "recovered", 200, &done)
	after, remote := c.mainBranch(a.ws), c.mainBranch(b)
	if done.Status != "completed" || done.Attempt != 2 || before.HeadSnapshotId == nil || after.HeadSnapshotId == nil || *before.HeadSnapshotId != *after.HeadSnapshotId || after.Generation != 4 || remote.Generation != 4 || remote.HeadSnapshotId == nil {
		t.Fatal(done, after, remote)
	}
	for snap, want := range map[string]string{*after.HeadSnapshotId: contentA, *remote.HeadSnapshotId: "remote"} {
		res := c.file(snap, "a.txt", nil)
		c.expect(res, "restored member", 200, nil)
		if string(res.body) != want {
			t.Fatal("wrong backend contents")
		}
	}
}
