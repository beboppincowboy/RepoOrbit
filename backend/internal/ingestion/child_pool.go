package ingestion

import (
	"context"
	"errors"
	"sync"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
)

type childCredential struct {
	kind string
	id   int64
}
type childCredentialKey struct{}
type childSlots struct {
	sem  chan struct{}
	refs int
}

// ChildPool limits child requests across repositories and credentials.
type ChildPool struct {
	global        chan struct{}
	perCredential int
	mu            sync.Mutex
	credentials   map[childCredential]*childSlots
}

func NewChildPool(perCredential, global int) *ChildPool {
	if perCredential <= 0 || global <= 0 {
		panic("child pool limits must be positive")
	}
	return &ChildPool{global: make(chan struct{}, global), perCredential: perCredential, credentials: make(map[childCredential]*childSlots)}
}

func (p *ChildPool) acquire(ctx context.Context) (func(), error) {
	key, _ := ctx.Value(childCredentialKey{}).(childCredential)
	p.mu.Lock()
	slots := p.credentials[key]
	if slots == nil {
		slots = &childSlots{sem: make(chan struct{}, p.perCredential)}
		p.credentials[key] = slots
	}
	slots.refs++
	p.mu.Unlock()
	releaseRef := func() {
		p.mu.Lock()
		slots.refs--
		if slots.refs == 0 {
			delete(p.credentials, key)
		}
		p.mu.Unlock()
	}
	select {
	case slots.sem <- struct{}{}:
	default:
		select {
		case slots.sem <- struct{}{}:
		case <-ctx.Done():
			releaseRef()
			return nil, ctx.Err()
		}
	}
	select {
	case p.global <- struct{}{}:
	default:
		select {
		case p.global <- struct{}{}:
		case <-ctx.Done():
			<-slots.sem
			releaseRef()
			return nil, ctx.Err()
		}
	}
	return func() { <-p.global; <-slots.sem; releaseRef() }, nil
}

func (d *Deps) childPool() *ChildPool {
	d.childPoolOnce.Do(func() {
		if d.ChildPool == nil {
			d.ChildPool = NewChildPool(2, 8)
		}
	})
	return d.ChildPool
}

// mapChildren joins all children and keeps a credential failure ahead of sibling cancellation.
func mapChildren[T, R any](ctx context.Context, pool *ChildPool, items []T, fn func(context.Context, T) (R, error)) ([]R, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]R, len(items))
	errs := make([]error, len(items))
	var wg sync.WaitGroup
	for i, item := range items {
		release, err := pool.acquire(ctx)
		if err != nil {
			errs[i] = err
			continue
		}
		wg.Add(1)
		go func(i int, item T) {
			defer wg.Done()
			defer release()
			results[i], errs[i] = fn(ctx, item)
			if errs[i] != nil {
				cancel()
			}
		}(i, item)
	}
	wg.Wait()
	var first error
	for _, err := range errs {
		if err == nil {
			continue
		}
		var api *githubapp.APIError
		if errors.As(err, &api) && api.Unauthorized() {
			return nil, err
		}
		var firstAPI *githubapp.APIError
		fatal := errors.Is(err, githubapp.ErrPermissionDenied) || errors.As(err, &api) && (api.RateLimited() || api.Status == 403)
		firstFatal := errors.Is(first, githubapp.ErrPermissionDenied) || errors.As(first, &firstAPI) && (firstAPI.RateLimited() || firstAPI.Status == 403)
		if first == nil || fatal && !firstFatal || errors.Is(first, context.Canceled) && !errors.Is(err, context.Canceled) {
			first = err
		}
	}
	if first != nil {
		return nil, first
	}
	return results, nil
}
