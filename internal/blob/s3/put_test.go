package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func requestStore(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	s, err := New(Config{Endpoint: server.URL, Region: "us-east-1", Bucket: "test-bucket",
		AccessKey: "test-access", SecretKey: "test-secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func singlePutStore(t *testing.T, key string, size int) (*Store, *atomic.Int32) {
	t.Helper()
	var puts atomic.Int32
	s := requestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/test-bucket/"+key || r.Header.Get("X-Amz-Copy-Source") != "" {
			t.Errorf("unexpected object request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodHead:
			if puts.Load() == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprint(size))
			w.Header().Set("Last-Modified", "Wed, 01 Jan 2025 00:00:00 GMT")
			// The current key changed immediately after the successful PUT.
			version := r.URL.Query().Get("versionId")
			if version == "" {
				version = "later"
			}
			w.Header().Set("X-Amz-Version-Id", version)
		case http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			puts.Add(1)
			w.Header().Set("X-Amz-Version-Id", "written")
		default:
			t.Errorf("unexpected %s", r.Method)
			w.WriteHeader(http.StatusForbidden)
		}
	})
	return s, &puts
}

func TestSmallObjectSinglePut(t *testing.T) {
	for _, size := range []int{0, 17, 64 << 10} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			data := bytes.Repeat([]byte("x"), size)
			h := contenthash.SumBytes(data)
			key := "ws/objects/" + h.Hex()
			s, puts := singlePutStore(t, key, size)
			put := func() (ports.ObjectInfo, bool, error) {
				return s.PutStream(t.Context(), "ws/objects", bytes.NewReader(data), int64(size), h,
					func(sum contenthash.Hash) string { return "ws/objects/" + sum.Hex() })
			}
			info, created, err := put()
			if err != nil || !created || puts.Load() != 1 || info.Key != key || info.Hash != h || info.Size != int64(size) || info.VersionID != "written" {
				t.Fatalf("first put: %+v created=%v puts=%d err=%v", info, created, puts.Load(), err)
			}
			info, created, err = put()
			if err != nil || created || puts.Load() != 1 || info.VersionID != "later" {
				t.Fatalf("reuse: %+v created=%v puts=%d err=%v", info, created, puts.Load(), err)
			}
		})
	}
}

func TestAssembleReusesObservedVersion(t *testing.T) {
	var heads atomic.Int32
	s := requestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/test-bucket/ws/final" || heads.Add(1) != 1 {
			t.Errorf("unexpected request after the observed version: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", "3")
		w.Header().Set("Last-Modified", "Wed, 01 Jan 2025 00:00:00 GMT")
		w.Header().Set("X-Amz-Version-Id", "original")
		w.Header().Set("ETag", `"verified"`)
	})
	got, err := s.Assemble(t.Context(), "ws/final", []ports.ObjectInfo{{Key: "ws/part", VersionID: "p1", Size: 3}})
	if err != nil || got.Key != "ws/final" || got.Size != 3 || got.ETag != "verified" || got.VersionID != "original" || heads.Load() != 1 {
		t.Fatalf("got %+v, err=%v, heads=%d", got, err, heads.Load())
	}
}

func TestSmallObjectRejectsBeforeWriting(t *testing.T) {
	s := requestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("unexpected %s for rejected input", r.Method)
		}
		w.WriteHeader(http.StatusNotFound)
	})
	ctx := t.Context()
	h := contenthash.SumBytes([]byte("abc"))
	for _, tc := range []struct {
		name  string
		src   io.Reader
		limit int64
		want  error
	}{
		{"hash", strings.NewReader("xyz"), 4, ports.ErrHashMismatch},
		{"limit", strings.NewReader("abcd"), 3, ports.ErrTooLarge},
		{"zero", strings.NewReader("a"), 0, ports.ErrTooLarge},
		{"interrupted", io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(io.ErrUnexpectedEOF)), 3, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, created, err := s.PutStream(ctx, "ws/objects", tc.src, tc.limit, h, func(contenthash.Hash) string {
				t.Fatal("called keyOf before verification")
				return ""
			})
			if !errors.Is(err, tc.want) || created {
				t.Fatalf("created=%v err=%v, want %v", created, err, tc.want)
			}
		})
	}
	for _, bad := range []string{"ab", "abcd"} {
		if _, err := s.PutIfAbsent(ctx, "ws/tree/node", strings.NewReader(bad), 3, h); !errors.Is(err, ports.ErrSizeMismatch) {
			t.Errorf("length %d: %v", len(bad), err)
		}
	}
}

func TestSmallTreeNodeSinglePut(t *testing.T) {
	const key = "ws/tree/aa/node.json.zst"
	data := []byte("node")
	s, puts := singlePutStore(t, key, len(data))
	for _, want := range []bool{true, false} {
		created, err := s.PutIfAbsent(t.Context(), key, bytes.NewReader(data), int64(len(data)), contenthash.SumBytes(data))
		if err != nil || created != want || puts.Load() != 1 {
			t.Fatalf("created=%v want=%v puts=%d err=%v", created, want, puts.Load(), err)
		}
	}
}

func TestCanceledProbeRemovesOnlyItsVersion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var deleted atomic.Bool
	s := requestStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("X-Amz-Version-Id", "probe")
		case http.MethodHead:
			cancel()
			w.WriteHeader(http.StatusForbidden)
		case http.MethodDelete:
			if r.URL.Query().Get("versionId") == "probe" && strings.HasPrefix(r.URL.Path, "/test-bucket/.mfgraph-check/") {
				deleted.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s", r.Method)
			w.WriteHeader(http.StatusForbidden)
		}
	})
	if err := s.Check(ctx); err == nil || !deleted.Load() {
		t.Fatalf("probe err=%v, exact version deleted=%v", err, deleted.Load())
	}
}
