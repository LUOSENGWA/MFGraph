// Package s3 stores workspace objects in an S3-compatible bucket.
package s3

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"

	"github.com/LUOSENGWA/MFGraph/internal/contenthash"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"github.com/LUOSENGWA/MFGraph/internal/scratchfile"
)

type Config struct {
	Endpoint, Region, Bucket           string
	AccessKey, SecretKey, SessionToken string
}

type Store struct {
	client    *minio.Core
	bucket    string
	log       *slog.Logger
	native    atomic.Int32 // unknown (0), observed (+1), unsupported (-1)
	versioned atomic.Bool
	checked   atomic.Bool
}

func New(cfg Config, log *slog.Logger) (*Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("s3: endpoint must be an HTTP(S) origin")
	}
	if err := s3utils.CheckValidBucketNameStrict(cfg.Bucket); err != nil {
		return nil, fmt.Errorf("s3: invalid bucket: %w", err)
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3: access key and secret key are required")
	}
	client, err := minio.NewCore(u.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, cfg.SessionToken),
		Secure: u.Scheme == "https", Region: cfg.Region,
	})
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Store{client: client, bucket: cfg.Bucket, log: log}, nil
}

func (s *Store) Capabilities() ports.Capabilities {
	supported := s.native.Load() > 0
	return ports.Capabilities{Range: true, Copy: true, List: true, Multipart: supported, Presign: supported, Versioning: s.versioned.Load()}
}

func storageErr(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch minio.ToErrorResponse(err).Code {
	case "NoSuchUpload", "NoSuchKey", "NoSuchObject", "NoSuchVersion", "NotFound":
		return fmt.Errorf("%w: %w", ports.ErrNotFound, err)
	case "InvalidRange", "RequestedRangeNotSatisfiable":
		return fmt.Errorf("%w: %w", ports.ErrInvalidRange, err)
	default:
		return fmt.Errorf("%w: %w", ports.ErrStorageUnavailable, err)
	}
}

func (s *Store) Stat(ctx context.Context, key string) (ports.ObjectInfo, error) {
	return s.StatVersion(ctx, key, "")
}

func (s *Store) StatVersion(ctx context.Context, key, version string) (ports.ObjectInfo, error) {
	i, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{VersionID: version})
	if err != nil {
		return ports.ObjectInfo{}, storageErr(err)
	}
	return ports.ObjectInfo{Key: key, Size: i.Size, ETag: i.ETag, ModTime: i.LastModified, VersionID: i.VersionID}, nil
}

func (s *Store) Get(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	return s.GetVersion(ctx, key, "", offset, length)
}

func (s *Store) GetVersion(ctx context.Context, key, version string, offset, length int64) (io.ReadCloser, error) {
	i, err := s.StatVersion(ctx, key, version)
	if err != nil {
		return nil, err
	}
	if offset < 0 || offset > i.Size {
		return nil, ports.ErrInvalidRange
	}
	n := i.Size - offset
	if length >= 0 {
		n = min(n, length)
	}
	if n == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	opts := minio.GetObjectOptions{VersionID: i.VersionID}
	if err := opts.SetMatchETag(i.ETag); err != nil {
		return nil, err
	}
	if n != i.Size {
		if err := opts.SetRange(offset, offset+n-1); err != nil {
			return nil, err
		}
	}
	body, _, _, err := s.client.GetObject(ctx, s.bucket, key, opts)
	return body, storageErr(err)
}

func (s *Store) Delete(ctx context.Context, key string) error {
	return storageErr(s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}))
}

// Reuse the version observed by this HEAD. Looking up the current key again
// could pick a different version or a delete marker.
func (s *Store) intact(ctx context.Context, info *ports.ObjectInfo) (bool, error) {
	i, err := s.Stat(ctx, info.Key)
	if errors.Is(err, ports.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if i.Size == info.Size {
		i.Hash = info.Hash
		*info = i
		return true, nil
	}
	s.log.Warn("replacing a damaged stored object", "key", info.Key, "size", i.Size, "expected_size", info.Size)
	return false, nil
}

func (s *Store) PutIfAbsent(ctx context.Context, key string, r io.Reader, size int64, h contenthash.Hash) (bool, error) {
	if h.IsZero() || size < 0 {
		return false, errors.New("s3: missing size or hash")
	}
	if ok, err := s.intact(ctx, &ports.ObjectInfo{Key: key, Size: size}); ok || err != nil {
		return false, err
	}
	_, created, err := s.put(ctx, path.Dir(key), r, size, size, h, func(contenthash.Hash) string { return key })
	return created, err
}

func (s *Store) PutStream(ctx context.Context, tmpDir string, r io.Reader, limit int64, expected contenthash.Hash,
	keyOf func(contenthash.Hash) string) (ports.ObjectInfo, bool, error) {
	return s.put(ctx, tmpDir, r, limit, -1, expected, keyOf)
}

const smallPutLimit = 64 << 10

// The multipart SDK treats io.ErrUnexpectedEOF from its part reader as a
// normal short final part. Keep an interruption from the source distinct,
// including when the same Read also supplies the last bytes of a full part.
type uploadSource struct {
	r   io.Reader
	err error
}

func (s *uploadSource) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = fmt.Errorf("read upload source: %w", err)
		return n, s.err
	}
	return n, err
}

// Peek one byte past the small-object threshold. Only EOF proves that the
// buffered prefix is the entire object. Larger streams still stage privately.
func (s *Store) put(ctx context.Context, dir string, r io.Reader, limit, exact int64, expected contenthash.Hash,
	keyOf func(contenthash.Hash) string) (ports.ObjectInfo, bool, error) {
	var zero ports.ObjectInfo
	if err := ctx.Err(); err != nil {
		return zero, false, err
	}
	limited := &io.LimitedReader{R: r, N: max(0, limit)}
	body := bufio.NewReaderSize(limited, smallPutLimit+1)
	head, peekErr := body.Peek(body.Size())
	if peekErr == io.EOF {
		n := int64(len(head))
		if err := checkEnd(limited, n, exact); err != nil {
			return zero, false, err
		}
		return s.publishSingle(ctx, bytes.NewReader(head), n, contenthash.SumBytes(head), expected, keyOf)
	}
	if peekErr != nil {
		return zero, false, peekErr
	}
	tmp := strings.TrimSuffix(dir, "/") + "/.tmp-" + rand.Text() + ".part"
	if err := s.probeMultipart(ctx, tmp); err != nil {
		return zero, false, err
	}
	if s.native.Load() < 0 {
		// body contains the buffered prefix through limit; r supplies the
		// extra byte needed to distinguish an exact fit from an overflow.
		return s.putSingle(ctx, io.MultiReader(body, r), limit, exact, expected, keyOf)
	}
	// S3 allows at most 10,000 parts. Pick a bounded part buffer that can
	// cover the declared limit up to the server's 5 TiB object maximum.
	partSize := max(int64(8<<20), (min(limit, int64(5<<40))+9999)/10000)
	h := contenthash.NewHasher()
	src := &uploadSource{r: io.TeeReader(body, h)}
	uploaded, err := s.client.Client.PutObject(ctx, s.bucket, tmp, src, -1,
		minio.PutObjectOptions{PartSize: uint64(partSize), NumThreads: 1})
	if err == nil {
		defer s.removeTemp(ctx, tmp, uploaded.VersionID)
	}
	if src.err != nil {
		return zero, false, src.err
	}
	if err != nil {
		return zero, false, storageErr(err)
	}
	if err := checkEnd(limited, uploaded.Size, exact); err != nil {
		return zero, false, err
	}
	sum := h.Sum()
	if !expected.IsZero() && sum != expected {
		return zero, false, ports.ErrHashMismatch
	}
	key := keyOf(sum)
	info := ports.ObjectInfo{Key: key, Size: uploaded.Size, Hash: sum}
	if ok, err := s.intact(ctx, &info); ok || err != nil {
		return info, false, err
	}
	dst := minio.CopyDestOptions{Bucket: s.bucket, Object: key}
	staged := minio.CopySrcOptions{Bucket: s.bucket, Object: tmp, VersionID: uploaded.VersionID}
	var copied minio.UploadInfo
	if info.Size <= 5<<30 {
		copied, err = s.client.Client.CopyObject(ctx, dst, staged)
	} else {
		copied, err = s.client.ComposeObject(ctx, dst, staged)
	}
	if err != nil {
		return zero, false, storageErr(err)
	}
	return s.published(ctx, info, copied.VersionID)
}

// EOF from a LimitedReader at the limit does not establish EOF on its source.
func checkEnd(r *io.LimitedReader, size, exact int64) error {
	if exact >= 0 && size != exact {
		return ports.ErrSizeMismatch
	}
	if r.N == 0 {
		var probe [1]byte
		n, err := io.ReadFull(r.R, probe[:])
		if n > 0 {
			if exact >= 0 {
				return ports.ErrSizeMismatch
			}
			return ports.ErrTooLarge
		}
		if err != io.EOF {
			return err
		}
	}
	return nil
}

// Single-PUT backends require a known content length. Verify the stream on
// local scratch space before publishing it under its content-derived name.
func (s *Store) putSingle(ctx context.Context, r io.Reader, limit, exact int64, expected contenthash.Hash,
	keyOf func(contenthash.Hash) string) (ports.ObjectInfo, bool, error) {
	var zero ports.ObjectInfo
	f, clean, err := scratchfile.New("mfgraph-s3-*")
	if err != nil {
		return zero, false, err
	}
	defer clean()
	h := contenthash.NewHasher()
	n, over, err := ports.ReadLimited(r, io.MultiWriter(f, h), limit)
	if err != nil {
		return zero, false, err
	}
	if exact >= 0 && (over || n != exact) {
		return zero, false, ports.ErrSizeMismatch
	}
	if over {
		return zero, false, ports.ErrTooLarge
	}
	return s.publishSingle(ctx, io.NewSectionReader(f, 0, n), n, h.Sum(), expected, keyOf)
}

func (s *Store) publishSingle(ctx context.Context, r io.Reader, n int64, sum, expected contenthash.Hash,
	keyOf func(contenthash.Hash) string) (ports.ObjectInfo, bool, error) {
	if !expected.IsZero() && sum != expected {
		return ports.ObjectInfo{}, false, ports.ErrHashMismatch
	}
	info := ports.ObjectInfo{Key: keyOf(sum), Size: n, Hash: sum}
	if ok, err := s.intact(ctx, &info); ok || err != nil {
		return info, false, err
	}
	uploaded, err := s.client.Client.PutObject(ctx, s.bucket, info.Key, r, n,
		minio.PutObjectOptions{DisableMultipart: true})
	if err != nil {
		return ports.ObjectInfo{}, false, storageErr(err)
	}
	return s.published(ctx, info, uploaded.VersionID)
}

// Remove just the temporary version from this call, even on cancellation.
func (s *Store) removeTemp(ctx context.Context, key, version string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.client.RemoveObject(cleanup, s.bucket, key, minio.RemoveObjectOptions{VersionID: version}); err != nil {
		s.log.Warn("cannot clean temporary S3 object", "key", key, "error", err)
	}
}

// Check only touches a fresh probe object belonging to this invocation.
func (s *Store) Check(ctx context.Context) error {
	key := ".mfgraph-check/" + rand.Text()
	i, err := s.client.Client.PutObject(ctx, s.bucket, key, strings.NewReader("ok"), 2, minio.PutObjectOptions{})
	if err != nil {
		return storageErr(err)
	}
	body, err := s.GetVersion(ctx, key, i.VersionID, 1, 1)
	if err == nil {
		b, readErr := io.ReadAll(io.LimitReader(body, 2))
		err = errors.Join(readErr, body.Close())
		if err == nil && string(b) != "k" {
			err = errors.New("range read returned wrong bytes")
		}
	}
	if err == nil {
		s.versioned.Store(i.VersionID != "" && i.VersionID != "null")
		err = s.probeMultipart(ctx, key+"/multipart")
	}
	// A disconnected readiness client must not strand the probe version.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	rmErr := s.client.RemoveObject(cleanup, s.bucket, key, minio.RemoveObjectOptions{VersionID: i.VersionID})
	if err == nil && rmErr == nil {
		s.checked.Store(true)
	}
	return storageErr(errors.Join(err, rmErr))
}

func (s *Store) published(ctx context.Context, info ports.ObjectInfo, version string) (ports.ObjectInfo, bool, error) {
	cur, err := s.StatVersion(ctx, info.Key, version)
	if err == nil && cur.Size != info.Size {
		return info, false, ports.ErrSizeMismatch
	}
	info.VersionID = cur.VersionID
	return info, err == nil, err
}

func (s *Store) DownloadURL(ctx context.Context, key, version string, ttl time.Duration) (string, error) {
	if ttl < time.Second || ttl > 15*time.Minute {
		return "", errors.New("invalid download lifetime")
	}
	params := url.Values{}
	if version != "" {
		params.Set("versionId", version)
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, key, ttl, params)
	if err != nil {
		return "", errors.New("cannot sign download")
	}
	return u.String(), nil
}
