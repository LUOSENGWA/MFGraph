package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
	"github.com/LUOSENGWA/MFGraph/internal/core"
)

func TestLeaseCredentialsAndExplicitRoot(t *testing.T) {
	c := caller{t: t, srv: newServiceServer(t, "/api/v1", core.Config{}), prefix: "/api/v1", token: token}
	var project gen.Project
	var ws gen.Workspace
	c.json("POST", "/projects", `{"name":"test"}`, 201, &project)
	c.json("POST", "/workspaces", `{"project_id":"`+project.ProjectId+`"}`, 201, &ws)
	path := "/workspaces/" + ws.WorkspaceId + "/locks"
	for _, body := range []string{`{"mode":"exclusive"}`, `{"mode":"exclusive","path_prefix":null}`, `{"mode":"exclusive","path_prefix":"a","ttl_seconds":0}`} {
		resp, b := c.call("POST", path, body, nil)
		if resp.StatusCode != 400 {
			t.Errorf("acquire %s returned %d %s", body, resp.StatusCode, b)
		}
	}
	c.wantError("POST", path, `{"mode":"exclusive","path_prefix":"../a"}`, nil, 422, "invalid_path")
	var list gen.LeaseList
	c.json("GET", path, "", 200, &list)
	if len(list.Items) != 0 {
		t.Fatal("invalid requests acquired a lease")
	}
	var l gen.LeaseCredential
	c.json("POST", path, `{"mode":"exclusive","path_prefix":""}`, 201, &l)
	route := "/locks/" + l.LockId
	n := strconv.FormatInt(l.FencingToken, 10)
	hdr := map[string]string{"X-MFGraph-Fencing-Token": n}
	c.wantError("POST", path, `{"mode":"shared","path_prefix":"a/b"}`, nil, 409, "lock_conflict")
	c.wantError("POST", route+"/break-glass", `{"reason":"test"}`, nil, 403, "capability_denied")
	c.wantError("POST", route+"/renew", `{"fencing_token":999}`, hdr, 400, "invalid_request")
	c.wantError("DELETE", route, "", nil, 400, "invalid_request")
	c.wantError("DELETE", route, "", map[string]string{"X-MFGraph-Fencing-Token": n + "0"}, 409, "stale_fencing")
	var renewed gen.LeaseCredential
	c.json("POST", route+"/renew", `{"fencing_token":`+n+`,"ttl_seconds":3600}`, 200, &renewed)
	if renewed.LockId != l.LockId || renewed.FencingToken != l.FencingToken || renewed.ExpiresAtUs <= l.ExpiresAtUs {
		t.Fatal("renew changed credentials or failed to extend expiry")
	}

	for _, header := range []string{"X-MFGraph-Lock-Id", "X-MFGraph-Fencing-Token"} {
		req, err := http.NewRequest("DELETE", c.srv.URL+c.prefix+route, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("X-MFGraph-Lock-Id", l.LockId)
		req.Header.Set("X-MFGraph-Fencing-Token", n)
		req.Header.Add(header, req.Header.Get(header))
		resp, err := c.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("duplicate %s returned %d", header, resp.StatusCode)
		}
	}
	c.wantError("POST", route+"/renew", `{}`, map[string]string{"X-MFGraph-Lock-Id": l.LockId + "," + l.LockId, "X-MFGraph-Fencing-Token": n}, 400, "invalid_request")
	resp, b := c.call("GET", path, "", nil)
	if resp.StatusCode != 200 || strings.Contains(string(b), "fencing_token") || json.Unmarshal(b, &list) != nil || len(list.Items) != 1 {
		t.Fatal("invalid lease listing")
	}
	for range 2 {
		resp, b := c.call("DELETE", route, "", hdr)
		if resp.StatusCode != 204 {
			t.Fatalf("release: %d %s", resp.StatusCode, b)
		}
	}
}
