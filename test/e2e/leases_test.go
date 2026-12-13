//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"strconv"
	"testing"
	"time"
)

func TestModuleLeaseBoundary(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	a := defaultClaims(projP)
	ws, br := s.workspace(a)
	h := s.upload(a, ws, "before")
	r, _ := s.commit(a, ws, br, 1, "", putChange("doc/a", h))
	s.expect(r, "legacy unlocked", 201, nil)
	path := "/workspaces/" + ws + "/locks"
	var l, next gen.LeaseCredential
	s.expect(s.json(a, "POST", path, map[string]any{"mode": "exclusive", "path_prefix": "doc", "holder_instance_id": "app-1"}), "acquire", 201, &l)
	r = s.json(a, "GET", path, nil)
	s.expect(r, "list", 200, nil)
	if bytes.Contains(r.body, []byte("fencing_token")) || bytes.Contains(r.body, []byte("app-1")) {
		t.Fatal("list leaked credential or instance")
	}
	h = s.upload(a, ws, "new")
	r, _ = s.commit(a, ws, br, 2, "", putChange("doc/a", h))
	s.expect(r, "legacy locked", 409, nil)
	if r.code() != "lock_conflict" {
		t.Fatal(r.code())
	}
	admin := func(id, op, g string) response {
		return s.do(a, "POST", modBase+"/locks/"+id+"/"+op, bytes.NewBufferString(`{"reason":"private admin note"}`), map[string]string{"Content-Type": "application/json", modPrefix + "MFGraph-Capabilities": g})
	}
	s.expect(admin(l.LockId, "takeover", "read,write"), "admin required", 403, nil)
	s.expect(admin(l.LockId, "takeover", "admin"), "replace credential", 200, &next)
	if next.FencingToken <= l.FencingToken || l.LockId == next.LockId {
		t.Fatal("invalid takeover")
	}
	commit := func(l gen.LeaseCredential) response {
		b, _ := json.Marshal(map[string]any{"branch_id": br, "expected_generation": 2, "changes": []map[string]any{putChange("doc/a", h)}})
		return s.do(a, "POST", modBase+"/workspaces/"+ws+"/commits", bytes.NewReader(b), map[string]string{"Content-Type": "application/json", "X-MFGraph-Lock-Id": l.LockId, "X-MFGraph-Fencing-Token": strconv.FormatInt(l.FencingToken, 10)})
	}
	r = commit(l)
	s.expect(r, "replaced", 409, nil)
	if r.code() != "stale_fencing" {
		t.Fatal(r.code())
	}
	s.expect(commit(next), "new credential", 201, nil)
	s.expect(admin(next.LockId, "break-glass", "admin"), "break", 204, nil)
	rows := m.waitHostRows(ws, 10, 10*time.Second)
	seen := 0
	for _, row := range rows {
		fields := map[string][]string{"mfgraph.lock_acquired": {"lock_id", "workspace_id", "mode", "expires_at_us"}, "mfgraph.lock_released": {"lock_id", "workspace_id", "mode"}}[row.kind]
		if len(fields) == 0 {
			continue
		}
		seen++
		data := row.env["data"].(map[string]any)
		if len(data) != len(fields) {
			t.Fatal("unexpected lock fields", row.kind)
		}
		for _, key := range fields {
			if _, ok := data[key]; !ok {
				t.Fatal("missing field", key)
			}
		}
	}
	if seen != 4 {
		t.Fatal("lock event count", seen)
	}
	var active int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM lock_exclusive_active WHERE workspace_id=?", ws).Scan(&active); err != nil || active != 0 {
		t.Fatal(active, err)
	}
}
