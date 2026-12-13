package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"strings"

	"github.com/LUOSENGWA/MFGraph/internal/blob/posix"
	"github.com/LUOSENGWA/MFGraph/internal/blob/s3"
	"github.com/LUOSENGWA/MFGraph/internal/config"
	"github.com/LUOSENGWA/MFGraph/internal/core"
	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

type checkedStore interface {
	ports.BlobStore
	Check(context.Context) error
}

func openStorage(cfg config.Config, log *slog.Logger) (map[string]checkedStore, string, error) {
	stores := make(map[string]checkedStore)
	primary := core.DefaultStorageBackendID
	if cfg.StorageRoot != "" {
		local, err := posix.New(cfg.StorageRoot, log)
		if err != nil {
			return nil, "", err
		}
		stores[primary] = local
	}
	if cfg.S3Endpoint != "" {
		store, err := s3.New(s3.Config{Endpoint: cfg.S3Endpoint, Bucket: cfg.S3Bucket, Region: cfg.S3Region,
			AccessKey: cfg.S3AccessKey, SecretKey: cfg.S3SecretKey, SessionToken: cfg.S3SessionToken}, log)
		// Keep credentials out of backend identity so rotating them is safe.
		origin := strings.TrimSuffix(cfg.S3Endpoint, "/")
		id := sha256.Sum256([]byte(origin + "/" + cfg.S3Bucket))
		if err != nil {
			return nil, "", err
		}
		backend := fmt.Sprintf("s3-%x", id[:16])
		stores[backend] = store
		if cfg.BlobBackend == "s3" {
			primary = backend
		}
	}
	if stores[primary] == nil {
		return nil, "", fmt.Errorf("default storage is not configured")
	}
	return stores, primary, nil
}
