package api_test

import (
	"fmt"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"github.com/LUOSENGWA/MFGraph/internal/core"
)

func TestProjectRestoreRequiresUnambiguousSelection(t *testing.T) {
	c := caller{t: t, srv: newServiceServer(t, "/api/v1", core.Config{}), prefix: "/api/v1", token: token}
	var p gen.Project
	var w gen.Workspace
	c.json("POST", "/projects", `{"name":"project"}`, 201, &p)
	c.json("POST", "/workspaces", `{"project_id":"`+p.ProjectId+`"}`, 201, &w)
	path := "/projects/" + p.ProjectId
	var snap gen.Snapshot
	c.json("POST", "/workspaces/"+w.WorkspaceId+"/snapshots", `{"root_manifest":{"files":[]}}`, 201, &snap)
	var commit gen.ProjectCommit
	body := fmt.Sprintf(`{"message":"save","entries":[{"workspace_id":%q,"snapshot_id":%q}]}`, w.WorkspaceId, snap.SnapshotId)
	c.json("POST", path+"/commits", body, 201, &commit)
	for _, bad := range []string{
		`"workspaces":null`, `"workspaces":[]`, `"workspace":[]`, `"workspace_ids":[]`,
		`"workspaces":[],"workspaces":null`, `"workspaces":null,"Workspaces":[]`,
		fmt.Sprintf(`"workspaces":[%q,%q]`, w.WorkspaceId, w.WorkspaceId),
	} {
		c.wantError("POST", path+"/restore", `{"project_commit_id":"`+commit.ProjectCommitId+`",`+bad+`}`, nil, 400, "invalid_request")
	}
	for _, bad := range []string{`"entries":null`, `"entries":[]`, `"expected_generation":null`, `"expected_generation":1,"expected_generation":2`, `"entry":[]`} {
		c.wantError("POST", path+"/commits", `{"message":"oops","auto_heads":true,`+bad+`}`, nil, 400, "invalid_request")
	}
	c.wantError("POST", "/snapshots/"+snap.SnapshotId+"/pin", `{"reason":"export","expires_at":null}`, nil, 400, "invalid_request")
	var op gen.RestoreOperation
	restore := `{"project_commit_id":"` + commit.ProjectCommitId + `"}`
	other := c
	other.token = otherToken
	other.wantError("POST", path+"/restore", restore, nil, 404, "not_found")
	c.wantError("POST", path+"/restore", restore, map[string]string{"X-MFGraph-Fencing-Token": "1"}, 409, "stale_fencing")
	c.json("POST", path+"/restore", restore, 200, &op)
	if op.Status != "completed" || len(op.Entries) != 1 || op.Entries[0].BranchId != w.MainBranchId {
		t.Fatal(op)
	}
	var before gen.Snapshot
	c.json("GET", "/snapshots/"+*op.Entries[0].PreRestoreSnapshotId, "", 200, &before)
	if len(before.ParentIds) != 0 {
		t.Fatal("ambiguous request already moved the branch")
	}
	c.wantError("POST", path+"/restore-operations/"+op.OperationId+"/retry", `{"workspaces":[]}`, nil, 400, "invalid_request")
}
