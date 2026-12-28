//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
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
	var audited int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM workspace_locks WHERE workspace_id=? AND status IN ('takeover','break-glass') AND reason=? AND active_key IS NULL", ws, "private admin note").Scan(&audited); err != nil || audited != 2 {
		t.Fatal("missing administrative audit", audited, err)
	}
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

func TestModuleLeaseRaceAndExpiry(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	c := defaultClaims(projP)
	ws, _ := s.workspace(c)
	path := "/workspaces/" + ws + "/locks"
	const n = 6
	ready := make(chan struct{})
	var wg sync.WaitGroup
	var results [n]response
	for i := range n {
		wg.Go(func() {
			<-ready
			prefix := "art"
			if i%2 == 1 {
				prefix = "art/cover"
			}
			results[i] = s.json(c, "POST", path, map[string]any{"path_prefix": prefix, "mode": "exclusive", "holder_instance_id": strconv.Itoa(i)})
		})
	}
	close(ready)
	wg.Wait()
	var l gen.LeaseCredential
	won := 0
	for _, r := range results {
		if r.status == 201 {
			s.expect(r, "acquire", 201, &l)
			won++
			continue
		}
		if r.status != 409 || r.code() != "lock_conflict" {
			t.Fatalf("unexpected race result %d %s", r.status, r.code())
		}
	}
	if won != 1 || l.FencingToken != 1 {
		t.Fatalf("winners=%d token=%d", won, l.FencingToken)
	}
	// Restart the module without modifying the lease. A new instance
	// cannot acquire an overlapping prefix without the original proof.
	s.stop()
	s = m.start(nil)
	s.expect(s.json(c, "POST", path, map[string]string{"mode": "shared", "path_prefix": "art"}), "restart", 409, nil)
	renew := func() response {
		return s.json(c, "POST", "/locks/"+l.LockId+"/renew", map[string]any{"fencing_token": l.FencingToken, "ttl_seconds": 1})
	}
	var v gen.LeaseCredential
	s.expect(renew(), "renew", 200, &v)
	if v.FencingToken != l.FencingToken || v.ExpiresAtUs >= l.ExpiresAtUs {
		t.Fatal("renewal did not reuse proof with new TTL")
	}
	// Observe expiry using the server's database clock.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var now int64
		if err := m.db.QueryRow("SELECT CAST(UNIX_TIMESTAMP(NOW(6))*1000000 AS SIGNED)").Scan(&now); err != nil {
			t.Fatal(err)
		}
		if now >= v.ExpiresAtUs {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("database time did not advance")
		}
		time.Sleep(50 * time.Millisecond)
	}
	r := renew()
	s.expect(r, "expired", 410, nil)
	if r.code() != "lock_expired" {
		t.Fatal(r.code())
	}
	var next gen.LeaseCredential
	s.expect(s.json(c, "POST", path, map[string]string{"mode": "exclusive", "path_prefix": "art"}), "reuse expired prefix", 201, &next)
	if next.FencingToken != 2 {
		t.Fatal("incorrect new token")
	}
	var retired int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM workspace_locks WHERE lock_id=? AND status='expired' AND active_key IS NULL", l.LockId).Scan(&retired); err != nil || retired != 1 {
		t.Fatal(retired, err)
	}
	expired := 0
	for _, row := range m.waitHostRows(ws, 5, 10*time.Second) {
		if row.kind != "mfgraph.lock_expired" {
			continue
		}
		data := row.env["data"].(map[string]any)
		if len(data) != 3 || data["lock_id"] != l.LockId || data["workspace_id"] != ws || data["expired_at_us"] != float64(v.ExpiresAtUs) {
			t.Fatal("invalid expiry event", data)
		}
		expired++
	}
	if expired != 1 {
		t.Fatal("expiry events", expired)
	}
}

func TestModuleLockedUpload(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	c := defaultClaims(projP)
	ws, br := s.workspace(c)
	base := "/workspaces/" + ws
	var ticket gen.UploadTicket
	s.expect(s.json(c, "POST", base+"/uploads", map[string]any{"path": "media/a", "size_bytes": 3}), "reserve", 201, &ticket)
	path := "/uploads/" + ticket.UploadId
	part := s.do(c, "PUT", modBase+path+"/parts?part_number=1", strings.NewReader("abc"), map[string]string{"Content-Type": "application/octet-stream"})
	s.expect(part, "part", 200, nil)
	var l gen.LeaseCredential
	s.expect(s.json(c, "POST", base+"/locks", map[string]string{"mode": "exclusive", "path_prefix": "media"}), "acquire", 201, &l)
	manifest := gen.CompleteUploadBody{Parts: []gen.PartETag{{PartNumber: 1, Etag: part.header.Get("ETag")}}}
	r := s.json(c, "POST", path+"/complete", manifest)
	s.expect(r, "missing credential", 409, nil)
	if r.code() != "lock_conflict" {
		t.Fatal(r.code())
	}
	check := func(used, reserved int64) {
		t.Helper()
		var u gen.WorkspaceUsage
		s.expect(s.json(c, "GET", base+"/usage", nil), "usage", 200, &u)
		if u.UsedBytes != used || u.ReservedBytes != reserved {
			t.Fatalf("usage: %+v", u)
		}
	}
	check(0, 3)
	protected := func(url string, body any, token int64) response {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return s.do(c, "POST", modBase+url, bytes.NewReader(raw), map[string]string{"Content-Type": "application/json", "X-MFGraph-Lock-Id": l.LockId, "X-MFGraph-Fencing-Token": strconv.FormatInt(token, 10)})
	}
	r = protected(path+"/complete", manifest, l.FencingToken+1)
	s.expect(r, "wrong token", 409, nil)
	if r.code() != "stale_fencing" {
		t.Fatal(r.code())
	}
	check(0, 3)
	var receipt gen.UploadReceipt
	s.expect(protected(path+"/complete", manifest, l.FencingToken), "complete", 200, &receipt)
	check(3, 0)
	s.expect(s.json(c, "POST", path+"/complete", manifest), "receipt replay", 200, nil)
	s.expect(protected(base+"/commits", map[string]any{"branch_id": br, "expected_generation": 1, "changes": []map[string]any{putChange("media/a", receipt.ContentHash)}}, l.FencingToken), "commit", 201, nil)
	check(3, 0)
}
