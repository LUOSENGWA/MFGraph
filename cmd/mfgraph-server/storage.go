package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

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

const (
	s3ReadinessTTL          = 5 * time.Second
	s3ReadinessProbeTimeout = 10 * time.Second
)

// Cache only the readiness endpoint's S3 probe. Explicit capability checks
// and local filesystem checks must still observe the current backend.
func storageReadiness(ctx context.Context, stores map[string]checkedStore, log *slog.Logger) func(context.Context) error {
	checks := make([]func(context.Context) error, 0, len(stores))
	for _, store := range stores {
		check := store.Check
		if _, ok := store.(*s3.Store); ok {
			check = cachedS3Probe(check)
			startup, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := check(startup)
			cancel()
			if err != nil {
				log.Warn("initial S3 probe failed, readiness will retry")
			}
		}
		checks = append(checks, check)
	}
	return func(ctx context.Context) error {
		for _, check := range checks {
			if err := check(ctx); err != nil {
				return err
			}
		}
		return nil
	}
}

// Concurrent polls share one probe. A failed probe is retried on the next
// poll, and a caller waiting for another poll can still meet its deadline.
func cachedS3Probe(probe func(context.Context) error) func(context.Context) error {
	type flight struct {
		done chan struct{}
		err  error
	}
	var mu sync.Mutex
	var active *flight
	var validUntil time.Time
	return func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		mu.Lock()
		if time.Now().Before(validUntil) {
			mu.Unlock()
			return nil
		}
		if f := active; f != nil {
			mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-f.done:
				return f.err
			}
		}
		f := &flight{done: make(chan struct{})}
		active = f
		mu.Unlock()

		// The probe is shared by every waiter, so it must outlive the caller
		// that happened to start it. A cancelled initiator returned earlier
		// must not turn a healthy probe into a failure for its peers.
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3ReadinessProbeTimeout)
		go func() {
			defer cancel()
			f.err = probe(probeCtx)
			mu.Lock()
			if f.err == nil {
				validUntil = time.Now().Add(s3ReadinessTTL)
			}
			active = nil
			close(f.done)
			mu.Unlock()
		}()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.done:
			return f.err
		}
	}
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
