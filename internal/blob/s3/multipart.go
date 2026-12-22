package s3

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

var _ ports.MultipartStore = (*Store)(nil)

func (s *Store) StartMultipart(ctx context.Context, key string) (string, error) {
	if s.native.Load() < 0 {
		return "", ports.ErrUnsupportedMultipart
	}
	id, err := s.client.NewMultipartUpload(ctx, s.bucket, key, minio.PutObjectOptions{})
	if notImplemented(err) {
		s.native.Store(-1)
		return "", ports.ErrUnsupportedMultipart
	}
	if err == nil {
		s.native.Store(1)
	}
	return id, storageErr(err)
}

func notImplemented(err error) bool {
	resp := minio.ToErrorResponse(err)
	return resp.Code == "NotImplemented" || resp.StatusCode == http.StatusNotImplemented || resp.StatusCode == http.StatusMethodNotAllowed
}

func (s *Store) probeMultipart(ctx context.Context, key string) error {
	if s.native.Load() != 0 {
		return nil
	}
	id, err := s.StartMultipart(ctx, key)
	if errors.Is(err, ports.ErrUnsupportedMultipart) {
		return nil
	}
	if err != nil {
		return err
	}
	// The caller may have timed out while the service created the probe.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return s.AbortMultipart(cleanup, key, id)
}

func (s *Store) PartURL(ctx context.Context, key, id string, number int, ttl time.Duration) (string, error) {
	u, err := s.client.Presign(ctx, http.MethodPut, s.bucket, key, ttl, url.Values{"uploadId": {id}, "partNumber": {strconv.Itoa(number)}})
	if err != nil {
		return "", storageErr(err)
	}
	return u.String(), nil
}

func (s *Store) ListParts(ctx context.Context, key, id string) ([]ports.Part, error) {
	var out []ports.Part
	marker := 0
	for {
		page, err := s.client.ListObjectParts(ctx, s.bucket, key, id, marker, 1000)
		if err != nil {
			return nil, storageErr(err)
		}
		for _, p := range page.ObjectParts {
			out = append(out, ports.Part{Number: p.PartNumber, Size: p.Size, ETag: strings.Trim(p.ETag, "\"")})
		}
		if !page.IsTruncated {
			return out, nil
		}
		if page.NextPartNumberMarker <= marker {
			return nil, errors.New("s3: part listing did not advance")
		}
		marker = page.NextPartNumberMarker
	}
}

func (s *Store) FinishMultipart(ctx context.Context, key, id string, parts []ports.Part) error {
	items := make([]minio.CompletePart, len(parts))
	for i, p := range parts {
		items[i] = minio.CompletePart{PartNumber: p.Number, ETag: p.ETag}
	}
	_, err := s.client.CompleteMultipartUpload(ctx, s.bucket, key, id, items, minio.PutObjectOptions{})
	return storageErr(err)
}

func (s *Store) AbortMultipart(ctx context.Context, key, id string) error {
	var err error
	if id == "" {
		if s.native.Load() < 0 {
			return nil
		}
		err = s.client.RemoveIncompleteUpload(ctx, s.bucket, key)
		if notImplemented(err) {
			return nil
		}
	} else {
		err = s.client.AbortMultipartUpload(ctx, s.bucket, key, id)
	}
	if minio.ToErrorResponse(err).Code == "NoSuchUpload" {
		return nil
	}
	return storageErr(err)
}

func (s *Store) StageURL(ctx context.Context, key string, size int64, ttl time.Duration) (string, error) {
	if ttl < time.Second || ttl > 15*time.Minute || size < 1 || size > 5<<30 {
		return "", ports.ErrInvalidRange
	}
	h := http.Header{"Content-Length": []string{strconv.FormatInt(size, 10)}}
	u, err := s.client.PresignHeader(ctx, http.MethodPut, s.bucket, key, ttl, nil, h)
	if err != nil {
		return "", ports.ErrStorageUnavailable
	}
	return u.String(), nil
}

func (s *Store) Assemble(ctx context.Context, key string, parts []ports.ObjectInfo) (ports.ObjectInfo, error) {
	if len(parts) == 0 || len(parts) > 10000 {
		return ports.ObjectInfo{}, ports.ErrInvalidRange
	}
	var total int64
	src := make([]minio.CopySrcOptions, len(parts))
	for i, p := range parts {
		if p.VersionID == "" || p.VersionID == "null" || p.Size > 5<<30 || p.Size < 1 || i < len(parts)-1 && p.Size < 5<<20 {
			return ports.ObjectInfo{}, ports.ErrInvalidRange
		}
		total += p.Size
		src[i] = minio.CopySrcOptions{Bucket: s.bucket, Object: p.Key, VersionID: p.VersionID}
	}
	existing := ports.ObjectInfo{Key: key, Size: total}
	if ok, err := s.intact(ctx, &existing); ok || err != nil {
		return existing, err
	}
	dst := minio.CopyDestOptions{Bucket: s.bucket, Object: key}
	var info minio.UploadInfo
	var err error
	if len(parts) == 1 {
		info, err = s.client.Client.CopyObject(ctx, dst, src[0])
	} else {
		info, err = s.client.ComposeObject(ctx, dst, src...)
	}
	if err != nil {
		return ports.ObjectInfo{}, storageErr(err)
	}
	obj, err := s.StatVersion(ctx, key, info.VersionID)
	if err == nil && obj.Size != total {
		return obj, ports.ErrSizeMismatch
	}
	return obj, err
}

// PrepareStaging supports clients that begin uploading before a readiness
// probe. A successful single PUT says nothing about multipart support.
func (s *Store) PrepareStaging(ctx context.Context) error {
	if s.checked.Load() {
		return nil
	}
	return s.Check(ctx)
}
