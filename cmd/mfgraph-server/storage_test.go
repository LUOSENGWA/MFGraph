package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LUOSENGWA/MFGraph/internal/blob/s3"
)

func TestS3ReadinessExpiresAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		unavailable := errors.New("unavailable")
		check := cachedS3Probe(func(context.Context) error {
			calls++
			if calls == 2 {
				return unavailable
			}
			return nil
		})
		ctx := t.Context()
		if err := check(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(s3ReadinessTTL - time.Millisecond)
		if err := check(ctx); err != nil || calls != 1 {
			t.Fatalf("cached check: calls=%d err=%v", calls, err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := check(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("cached check ignored cancellation: %v", err)
		}
		time.Sleep(time.Millisecond)
		if err := check(ctx); !errors.Is(err, unavailable) {
			t.Fatalf("expired success masked failure: %v", err)
		}
		if err := check(ctx); err != nil || calls != 3 {
			t.Fatalf("retry: calls=%d err=%v", calls, err)
		}
	})
}

func TestS3ReadinessConcurrentPolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		unavailable := errors.New("unavailable")
		check := cachedS3Probe(func(context.Context) error {
			calls.Add(1)
			<-release
			return unavailable
		})
		results := make(chan error, 8)
		for range cap(results) {
			go func() { results <- check(t.Context()) }()
		}
		synctest.Wait()
		short, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if err := check(short); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiter deadline: %v", err)
		}
		close(release)
		for range cap(results) {
			if err := <-results; !errors.Is(err, unavailable) {
				t.Fatalf("shared failure: %v", err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("got %d probes for concurrent polls", calls.Load())
		}
	})
}

func TestS3ReadinessProbesAtStartup(t *testing.T) {
	var puts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts.Add(1)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	store, err := s3.New(s3.Config{Endpoint: server.URL, Region: "us-east-1", Bucket: "test-bucket",
		AccessKey: "test-access", SecretKey: "test-secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	check := storageReadiness(t.Context(), map[string]checkedStore{"s3": store}, log)
	if puts.Load() != 1 {
		t.Fatalf("startup probes: %d", puts.Load())
	}
	if err := check(t.Context()); err == nil || puts.Load() != 2 {
		t.Fatalf("failed startup probe must retry: puts=%d err=%v", puts.Load(), err)
	}
}
func TestS3ReadinessInitiatorCancelDoesNotAbortProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		check := cachedS3Probe(func(context.Context) error {
			calls.Add(1)
			<-release
			return nil
		})
		initCtx, cancelInit := context.WithCancel(t.Context())
		initDone := make(chan error, 1)
		go func() { initDone <- check(initCtx) }()
		synctest.Wait()
		waiterDone := make(chan error, 1)
		go func() { waiterDone <- check(t.Context()) }()
		synctest.Wait()
		cancelInit()
		if err := <-initDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("initiator cancellation: %v", err)
		}
		close(release)
		if err := <-waiterDone; err != nil {
			t.Fatalf("waiter inherited initiator cancellation: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("probes=%d, want one shared probe", calls.Load())
		}
	})
}
