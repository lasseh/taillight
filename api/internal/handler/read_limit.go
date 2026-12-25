package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ReadLimitPerPrincipal caps the log read requests (lists, stats, exports)
// one user runs at once, so one principal cannot hold most of the read pool's
// connections. It is also the cap per anonymous client IP when that IP is the
// real client's.
const ReadLimitPerPrincipal = 4

const (
	// readLimitWait is how long a request over the cap waits for a slot.
	// It stays under the SPA's 15s and the TUI's 10s client timeouts, so a
	// burst of page-load requests queues instead of failing.
	readLimitWait = 8 * time.Second
)

// ReadLimiter caps concurrent log read requests per principal: the
// authenticated user, or the client IP when the request is anonymous (the key
// SSE subscriptions are capped by, see sseClientKey). A request over the cap
// waits for a slot, then gets 429. A stream holds a slot only for its backfill
// query.
type ReadLimiter struct {
	max     int // per authenticated user
	anonMax int // per client IP of anonymous requests
	wait    time.Duration

	mu    sync.Mutex
	slots map[string]*principalSlots
}

// principalSlots is one principal's semaphore. refs counts the requests that
// hold or wait for a slot, so the entry is dropped once the last one leaves.
type principalSlots struct {
	sem  chan struct{}
	refs int
}

// NewReadLimiter returns a ReadLimiter with the default per-user cap and
// anonMax as the cap per client IP of anonymous requests. When the client IP
// may be a reverse proxy's (no real_ip_header), every anonymous user behind
// that proxy shares one IP, so callers pass a cap that does not hold them to
// one person's share.
func NewReadLimiter(anonMax int) *ReadLimiter {
	return &ReadLimiter{
		max:     ReadLimitPerPrincipal,
		anonMax: max(anonMax, 1),
		wait:    readLimitWait,
		slots:   make(map[string]*principalSlots),
	}
}

// Middleware runs next once the request's principal has a free slot.
func (l *ReadLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release, err := l.acquire(r.Context(), sseClientKey(r))
		if errors.Is(err, errNoReadSlot) {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "too_many_requests", "too many concurrent requests, retry shortly")
			return
		}
		if err != nil {
			return // the client is gone
		}
		defer release()
		next.ServeHTTP(w, r)
	})
}

// errNoReadSlot means that no slot came free within the limiter's wait.
var errNoReadSlot = errors.New("no free read slot")

// acquire waits for a slot of the principal key and returns the function that
// frees it. It gives up with errNoReadSlot, or with ctx's error when ctx ends
// first. A nil limiter has no limit.
func (l *ReadLimiter) acquire(ctx context.Context, key string) (release func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	s := l.join(key)
	timer := time.NewTimer(l.wait)
	defer timer.Stop()
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem; l.leave(key, s) }, nil
	case <-timer.C:
		err = errNoReadSlot
	case <-ctx.Done():
		err = ctx.Err()
	}
	l.leave(key, s)
	return nil, err
}

func (l *ReadLimiter) join(key string) *principalSlots {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.slots[key]
	if s == nil {
		limit := l.max
		if !strings.HasPrefix(key, "user:") {
			limit = l.anonMax
		}
		s = &principalSlots{sem: make(chan struct{}, limit)}
		l.slots[key] = s
	}
	s.refs++
	return s
}

func (l *ReadLimiter) leave(key string, s *principalSlots) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s.refs--
	if s.refs == 0 {
		delete(l.slots, key)
	}
}
