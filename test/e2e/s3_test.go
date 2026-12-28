//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func useS3(t *testing.T, e env) *minio.Client {
	t.Helper()
	endpoint := os.Getenv("MFGRAPH_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set MFGRAPH_TEST_S3_ENDPOINT to test a real bucket")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	e["MFGRAPH_BLOB_BACKEND"], e["MFGRAPH_S3_ENDPOINT"], e["AWS_REGION"] = "s3", endpoint, "us-east-1"
	e["AWS_ACCESS_KEY_ID"] = os.Getenv("MFGRAPH_TEST_S3_ACCESS_KEY")
	e["AWS_SECRET_ACCESS_KEY"] = os.Getenv("MFGRAPH_TEST_S3_SECRET_KEY")
	bucket := "mfgraph-e2e-" + strings.ToLower(rand.Text())
	e["MFGRAPH_S3_BUCKET"] = bucket
	c, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(e["AWS_ACCESS_KEY_ID"], e["AWS_SECRET_ACCESS_KEY"], ""), Secure: u.Scheme == "https", Region: e["AWS_REGION"]})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: e["AWS_REGION"]}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for o := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
			if o.Err != nil {
				t.Error(o.Err)
				break
			}
			if err := c.RemoveObject(ctx, bucket, o.Key, minio.RemoveObjectOptions{VersionID: o.VersionID}); err != nil {
				t.Error(err)
			}
		}
		if err := c.RemoveBucket(ctx, bucket); err != nil {
			t.Error(err)
		}
	})
	if err := c.EnableVersioning(ctx, bucket); err != nil {
		t.Fatal("test bucket versioning", err)
	}
	v, err := c.GetBucketVersioning(ctx, bucket)
	if err != nil || v.Status != "Enabled" {
		t.Fatalf("versioning: %v %v", v.Status, err)
	}
	return c
}

func TestStandaloneS3(t *testing.T) {
	e := newEnv(t)
	// Seed a local workspace first and keep its files through the switch.
	local := start(t, e)
	old := seed(t, local.client(tokenA))
	local.stop()
	useS3(t, e)
	s := start(t, e)
	c := s.client(tokenA)
	c.expect(c.json("GET", "/readyz", nil, nil), "S3 ready", 200, nil)
	if got := c.file(old.first.SnapshotId, "a.txt", nil); got.status != 200 || string(got.body) != contentA {
		t.Fatal("lost local content after changing the default", got.status)
	}
	next := c.commit(old.ws.WorkspaceId, old.branch.BranchId, old.first.Generation, put("local", c.upload(old.ws.WorkspaceId, "still local")))
	sd := seed(t, c)
	s.stop()
	e["MFGRAPH_BLOB_BACKEND"] = "posix"
	second := start(t, e)
	c = second.client(tokenA)
	if got := c.file(next.SnapshotId, "local", nil); got.status != 200 || string(got.body) != "still local" {
		t.Fatal("local workspace was rebound", got.status)
	}
	remote := c.commit(sd.ws.WorkspaceId, sd.branch.BranchId, sd.first.Generation, put("remote", c.upload(sd.ws.WorkspaceId, "still remote")))
	if got := c.file(remote.SnapshotId, "remote", nil); got.status != 200 || string(got.body) != "still remote" {
		t.Fatal("S3 workspace was rebound", got.status)
	}
	r := c.file(sd.first.SnapshotId, "a.txt", map[string]string{"Range": "bytes=1-3"})
	if r.status != 206 || string(r.body) != contentA[1:4] {
		t.Fatalf("S3 after restart: %d %q", r.status, r.body)
	}

	second.stop()
	delete(e, "MFGRAPH_S3_ENDPOINT")
	delete(e, "MFGRAPH_S3_BUCKET")
	c = start(t, e).client(tokenA)
	c.expect(c.file(remote.SnapshotId, "remote", nil), "unconfigured backend", 503, nil)
	c.expect(c.file(next.SnapshotId, "local", nil), "unaffected local store", 200, nil)
}

func TestStandaloneS3Packs(t *testing.T) {
	e := newEnv(t)
	useS3(t, e)
	testPackedContent(t, e)
}

// A delete marker hides the current key, but the staged version still exists.
func TestStandaloneS3PackStagedVersion(t *testing.T) {
	e := newEnv(t)
	store := useS3(t, e)
	c := start(t, e).client(tokenA)
	ws := c.createWorkspace(c.createProject("versioned pack").ProjectId)
	br := c.mainBranch(ws)
	const data = "original staged object"
	hash := c.upload(ws.WorkspaceId, data)
	ctx := t.Context()
	bucket := e["MFGRAPH_S3_BUCKET"]
	var staged minio.ObjectInfo
	for o := range store.ListObjectsIter(ctx, bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
		if o.Err != nil {
			t.Fatal(o.Err)
		}
		if strings.HasSuffix(o.Key, "/"+strings.TrimPrefix(hash, "sha256:")) {
			staged = o
		}
	}
	if staged.VersionID == "" || staged.VersionID == "null" {
		t.Fatal("staged object has no version")
	}
	if err := store.RemoveObject(ctx, bucket, staged.Key, minio.RemoveObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	snap := c.commit(ws.WorkspaceId, br.BranchId, br.Generation, put("small", hash))
	// Reading the snapshot must now depend only on the pack.
	if err := store.RemoveObject(ctx, bucket, staged.Key, minio.RemoveObjectOptions{VersionID: staged.VersionID}); err != nil {
		t.Fatal(err)
	}
	if got := c.file(snap.SnapshotId, "small", nil); got.status != 200 || string(got.body) != data {
		t.Fatalf("packed file from pinned version: %d %q", got.status, got.body)
	}
}

func TestModuleS3Range(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	useS3(t, m.env)
	s := m.start(nil)
	c := claims{token: modToken, actor: "worker", actorType: "worker", project: projP}
	ws, br := s.workspace(c)
	h := s.upload(c, ws, "a protected object")
	r, snap := s.commit(c, ws, br, 1, "", putChange("a.txt", h))
	s.expect(r, "commit", 201, nil)
	r = s.do(c, "GET", modBase+"/snapshots/"+snap+"/file?path=a.txt", nil, map[string]string{"Range": "bytes=2-10"})
	s.expect(r, "read", 206, nil)
	if string(r.body) != "protected" {
		t.Fatal("bad range")
	}
}
