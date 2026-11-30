package ingestion

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
)

func TestChildPoolLimitsAndCancellation(t *testing.T) {
	pool := NewChildPool(2, 3)
	var current, peak atomic.Int32
	var wg sync.WaitGroup
	for id := int64(1); id <= 2; id++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			ctx := context.WithValue(context.Background(), childCredentialKey{}, childCredential{"user", id})
			_, err := mapChildren(ctx, pool, make([]int, 10), func(context.Context, int) (int, error) {
				n := current.Add(1)
				for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				time.Sleep(time.Millisecond)
				current.Add(-1)
				return 0, nil
			})
			if err != nil {
				t.Error(err)
			}
		}(id)
	}
	wg.Wait()
	if peak.Load() > 3 || peak.Load() < 2 {
		t.Fatalf("global peak=%d", peak.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	one := NewChildPool(1, 1)
	release, err := one.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := one.acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting: %v", err)
	}
	release()
	if len(one.global) != 0 || len(one.credentials) != 0 {
		t.Fatal("slots leaked")
	}
}

func TestChildPoolUnauthorizedWinsCancellation(t *testing.T) {
	pool := NewChildPool(2, 2)
	started := make(chan struct{})
	_, err := mapChildren(context.Background(), pool, []int{0, 1}, func(ctx context.Context, i int) (int, error) {
		if i == 0 {
			close(started)
			<-ctx.Done()
			return 0, ctx.Err()
		}
		<-started
		return 0, &githubapp.APIError{Status: http.StatusUnauthorized}
	})
	var api *githubapp.APIError
	if !errors.As(err, &api) || !api.Unauthorized() {
		t.Fatalf("got %v", err)
	}
}

func TestChildPoolPerCredentialLimitAndFatalCancellation(t *testing.T) {
	pool := NewChildPool(2, 8)
	var inFlight, peak atomic.Int32
	_, err := mapChildren(context.Background(), pool, make([]int, 20), func(context.Context, int) (int, error) {
		n := inFlight.Add(1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		time.Sleep(time.Millisecond)
		inFlight.Add(-1)
		return 0, nil
	})
	if err != nil || peak.Load() != 2 {
		t.Fatalf("peak=%d err=%v", peak.Load(), err)
	}
	started := make(chan struct{})
	canceled := make(chan struct{})
	_, err = mapChildren(context.Background(), pool, []int{0, 1}, func(ctx context.Context, i int) (int, error) {
		if i == 0 {
			close(started)
			<-ctx.Done()
			close(canceled)
			return 0, ctx.Err()
		}
		<-started
		return 0, &githubapp.APIError{Status: http.StatusForbidden, RetryAt: time.Now().Add(time.Minute)}
	})
	var api *githubapp.APIError
	if !errors.As(err, &api) || !api.RateLimited() {
		t.Fatalf("got %v", err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("sibling was not joined")
	}
}
