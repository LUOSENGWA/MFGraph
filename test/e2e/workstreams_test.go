//go:build e2e

package e2e

import (
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
)

func TestModuleBranchesAndCheckpoints(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	c := defaultClaims(projP)
	ws, main := s.workspace(c)
	prefix := "/workspaces/" + ws
	hash := s.upload(c, ws, "text")
	r, snap := s.commit(c, ws, main, 1, "", putChange("x", hash))
	s.expect(r, "seed", 201, nil)
	var stream gen.WorkstreamCreated
	s.expect(s.json(c, "POST", prefix+"/workstreams", map[string]string{"display_name": "Review"}), "workstream", 201, &stream)
	id := stream.Workstream.WorkstreamId
	if id == "" || stream.Branch.RefName != "workstreams/"+id+"/main" || stream.Branch.HeadSnapshotId == nil || *stream.Branch.HeadSnapshotId != snap {
		t.Fatal("unexpected stream default")
	}
	var side gen.Branch
	branch := func(name string) response {
		return s.json(c, "POST", prefix+"/branches", map[string]string{"branch_name": name, "workstream_id": id, "from_snapshot_id": snap})
	}
	s.expect(branch("Edit"), "branch", 201, &side)
	s.expect(branch("edit"), "duplicated case", 409, nil)
	s.expect(s.json(c, "DELETE", prefix+"/branches/"+main, nil), "cannot delete main", 409, nil)
	s.expect(s.json(c, "DELETE", prefix+"/branches/"+side.BranchId, nil), "archive side", 204, nil)
	var checkpoint gen.Snapshot
	s.expect(s.json(c, "POST", prefix+"/snapshots", map[string]any{"branch_id": main, "trigger_kind": "checkpoint"}), "checkpoint", 201, &checkpoint)
	if checkpoint.TriggerKind != "checkpoint" || len(checkpoint.ParentIds) != 1 || checkpoint.ParentIds[0] != snap {
		t.Fatal("bad checkpoint")
	}
	var current string
	if err := m.db.QueryRow("SELECT head_snapshot_id FROM branches WHERE branch_id=?", main).Scan(&current); err != nil || current != snap {
		t.Fatal("moved head", err)
	}
	manifest := map[string]any{"files": []map[string]any{{"path": "imported.txt", "hash": hash, "size_bytes": 4}}}
	in := map[string]any{"branch_id": main, "root_manifest": manifest, "expected_generation": 2, "move_branch": true}
	var imported gen.Snapshot
	s.expect(s.json(c, "POST", prefix+"/snapshots", in), "import", 201, &imported)
	s.expect(s.json(c, "POST", prefix+"/snapshots", in), "stale generation", 409, nil)
	file := s.json(c, "GET", "/snapshots/"+imported.SnapshotId+"/file?path=imported.txt", nil)
	if string(file.body) != "text" {
		t.Fatal("imported bytes", file.status)
	}
	s.expect(s.json(c, "POST", "/workstreams/"+id+"/archive", nil), "archive workstream", 204, nil)
	s.expect(branch("late"), "read-only", 409, nil)
	r, _ = s.commit(c, ws, stream.Branch.BranchId, 2, "", putChange("y", hash))
	s.expect(r, "archived commit", 409, nil)
	s.expect(s.json(c, "GET", "/snapshots/"+snap, nil), "old snapshot", 200, nil)
}
