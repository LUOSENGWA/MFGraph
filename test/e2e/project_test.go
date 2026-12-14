//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"strconv"
	"testing"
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
	s.expect(s.json(c, "DELETE", "/pins/"+pin.PinId, nil), "unpin", 204, nil)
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
	if second.Consistency != "observed" || second.ParentCommitId == nil || *second.ParentCommitId != first.ProjectCommitId || len(second.Entries) != 2 {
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
	body["workspaces"] = []string{a}
	s.expect(s.json(c, "POST", p+"/restore", body), "selected", 200, &op)
	if len(op.Entries) != 1 || op.Entries[0].WorkspaceId != a || op.Status != "completed" {
		t.Fatal(op)
	}
}
