//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/api/gen"
)

func TestModuleMissingLedger(t *testing.T) {
	m := newModuleEnv(t)
	m.migrate()
	s := m.start(nil)
	c := defaultClaims(projP)
	ws, _ := s.workspace(c)
	base := "/workspaces/" + ws
	var ticket gen.UploadTicket
	init := map[string]any{"path": "a", "size_bytes": 3}
	s.expect(s.json(c, "POST", base+"/uploads", init), "reserve", 201, &ticket)
	part := s.do(c, "PUT", modBase+"/uploads/"+ticket.UploadId+"/parts?part_number=1", strings.NewReader("abc"), map[string]string{"Content-Type": "application/octet-stream"})
	s.expect(part, "part", 200, nil)
	if _, err := m.db.Exec("DELETE FROM workspace_usage WHERE workspace_id=?", ws); err != nil {
		t.Fatal(err)
	}
	parts := []gen.PartETag{{PartNumber: 1, Etag: part.header.Get("ETag")}}
	for op, r := range map[string]response{
		"usage":    s.json(c, "GET", base+"/usage", nil),
		"reserve":  s.json(c, "POST", base+"/uploads", init),
		"complete": s.json(c, "POST", "/uploads/"+ticket.UploadId+"/complete", gen.CompleteUploadBody{Parts: parts}),
		"whole":    s.do(c, "PUT", modBase+"/objects/"+ws, strings.NewReader("xyz"), map[string]string{"Content-Type": "application/octet-stream"}),
	} {
		if r.status != 503 || r.code() != "db_unavailable" {
			t.Errorf("%s: got %d %s", op, r.status, r.code())
		}
	}
	var blobs, sessions int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM blobs WHERE workspace_id=?", ws).Scan(&blobs); err != nil {
		t.Fatal(err)
	}
	if err := m.db.QueryRow("SELECT COUNT(*) FROM upload_sessions WHERE workspace_id=?", ws).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if blobs != 0 || sessions != 1 {
		t.Fatalf("failed accounting left %d blobs and %d sessions", blobs, sessions)
	}
}

func TestModuleUpload(t *testing.T) {
	t.Run("small", func(t *testing.T) { moduleUpload(t, 2, "whole") })
	if os.Getenv("MFGRAPH_E2E_LARGE_RESUME") == "1" {
		for _, n := range []int{64, 640} {
			t.Run(fmt.Sprintf("%dGiB", n/64), func(t *testing.T) { moduleUpload(t, n, "whole") })
		}
		t.Run("10GiB-fixed", func(t *testing.T) { moduleUpload(t, 640, "fixed") })
	}
}

func moduleUpload(t *testing.T, count int, layout string) {
	m := newModuleEnv(t)
	m.migrate()
	debug := env{"MFGRAPH_LOG_LEVEL": "debug"}
	s := m.start(debug)
	var logBefore string
	actor := defaultClaims(projP)
	ws, br := s.workspace(actor)
	const size = 16 << 20
	total := int64(size) * int64(count)
	route := "/workspaces/" + ws + "/uploads"
	r := s.json(actor, "POST", route, map[string]any{"path": "over", "size_bytes": int64(10<<30) + 1})
	s.expect(r, "one byte above the hard limit", 413, nil)
	if r.code() != "file_too_large" {
		t.Fatal(r.code())
	}
	start := time.Now()
	var u gen.UploadTicket
	init := map[string]any{"path": "large.bin", "size_bytes": total}
	if layout == "fixed" {
		init["chunking"] = layout
	}
	s.expect(s.json(actor, "POST", route, init), "reserve", 201, &u)
	if u.PartSize != size || u.TotalParts != count || u.Mode != "proxy" {
		t.Fatal("wrong transport parameters")
	}
	path := "/uploads/" + u.UploadId
	payload := make([]byte, size)
	// Non-compressible bytes and a unique prefix per part defeat deduplication.
	for i := 0; i < size; i += 32 {
		block := sha256.Sum256([]byte(strconv.Itoa(i)))
		copy(payload[i:], block[:])
	}
	parts := make([]gen.PartETag, count)
	h := sha256.New()
	sample := func(index int) {
		pid := strconv.Itoa(s.cmd.Process.Pid)
		if b, err := exec.Command("ps", "-o", "rss=", "-p", pid).Output(); err == nil {
			t.Logf("parts=%d rss_KiB=%s elapsed=%s", index, strings.TrimSpace(string(b)), time.Since(start))
		}
	}
	for i := 0; i < count; i++ {
		if i == count/2 {
			s.kill()
			logBefore = s.logs.String()
			s = m.start(debug)
			var st gen.UploadStatus
			s.expect(s.json(actor, "GET", path, nil), "resume after kill", 200, &st)
			if st.VerifiedBytes != int64(i*size) || len(st.Uploaded) != i || len(st.Missing) != count-i {
				t.Fatalf("progress mismatch %d/%d/%d", st.VerifiedBytes, len(st.Uploaded), len(st.Missing))
			}
			for j, n := range st.Missing {
				if n != i+j+1 {
					t.Fatal("bad missing list")
				}
			}
		}
		if i%32 == 0 {
			sample(i)
		}
		binary.BigEndian.PutUint64(payload, uint64(i))
		h.Write(payload)
		r := s.do(actor, "PUT", modBase+path+"/parts?part_number="+strconv.Itoa(i+1), bytes.NewReader(payload), map[string]string{"Content-Type": "application/octet-stream"})
		s.expect(r, "part", 200, nil)
		parts[i] = gen.PartETag{PartNumber: i + 1, Etag: r.header.Get("ETag")}
	}
	sample(count)
	before := time.Now()
	var receipt, replay gen.UploadReceipt
	body := gen.CompleteUploadBody{Parts: parts}
	s.expect(s.json(actor, "POST", path+"/complete", body), "complete", 200, &receipt)
	finish := time.Since(before)
	sample(count)
	expected := fmt.Sprintf("sha256:%x", h.Sum(nil))
	if receipt.ContentHash != expected || !receipt.Staged || receipt.SizeBytes != total {
		t.Fatal("incorrect digest or size")
	}
	s.expect(s.json(actor, "POST", path+"/complete", body), "repeat", 200, &replay)
	if receipt != replay {
		t.Fatal("receipt changed")
	}
	var keys int
	if err := m.db.QueryRow("SELECT COUNT(DISTINCT storage_key) FROM blob_extents WHERE workspace_id=? AND blob_hash=?", ws, strings.TrimPrefix(expected, "sha256:")).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if layout == "fixed" && keys != count || layout == "whole" && keys != 1 {
		t.Fatalf("unexpected extent count for %s: %d", layout, keys)
	}
	parts[0].Etag = "changed"
	s.expect(s.json(actor, "POST", path+"/complete", body), "different manifest", 409, nil)
	// Sum actual bytes read and written at the POSIX adapter before any
	// snapshot or client download. Disk cache effects are not counted.
	var readBytes, writtenBytes int64
	for line := range strings.SplitSeq(logBefore+s.logs.String(), "\n") {
		if !strings.Contains(line, "POSIX ") {
			continue
		}
		var row struct {
			Msg   string
			Bytes int64
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		switch row.Msg {
		case "POSIX read":
			readBytes += row.Bytes
		case "POSIX write":
			writtenBytes += row.Bytes
		}
	}
	t.Logf("POSIX before commit read_bytes=%d write_bytes=%d", readBytes, writtenBytes)
	if readBytes != total || writtenBytes != 2*total {
		t.Fatal("unexpected storage I/O")
	}
	r, snap := s.commit(actor, ws, br, 1, "", putChange("large.bin", receipt.ContentHash))
	s.expect(r, "commit", 201, nil)
	t.Logf("layout=%s bytes=%d parts=%d keys=%d sent_once=%d complete=%s elapsed_to_commit=%s hash=%s", layout, total, count, keys, len(parts), finish, time.Since(start), expected)
	req, err := http.NewRequest("GET", modBase+"/snapshots/"+snap+"/file?path=large.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range actor.headers() {
		req.Header.Set(k, v)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	read := sha256.New()
	n, err := io.Copy(read, resp.Body)
	if resp.StatusCode != 200 || n != total || err != nil || !bytes.Equal(read.Sum(nil), h.Sum(nil)) {
		t.Fatal("streamed download mismatch", n, err)
	}
	t.Logf("verified download bytes=%d total=%s", n, time.Since(start))
}
