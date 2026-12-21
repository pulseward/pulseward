// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Global memory budget of the ingest requests being read, decoded and stored: a few KB of gzip can
// ask for gigabytes. A request charges every byte it reads, and each payload it decodes with
// decodeFactor: everything alive while an event is decoded and normalized is up to about 100 times
// its JSON (arrays of tiny objects; real events allocate about 14 times). The largest request
// (maxBody plus one event of maxEventItem) fits one project's half of the budget.
//
// The Sentry SDKs do not send a refused event again, so a request waits up to memWait for its share
// and there is no cap on concurrent requests: a project's burst queues instead of losing events.
const (
	memBudget        = 512 << 20
	projectMemBudget = memBudget / 2
	decodeFactor     = 100
	memWait          = 5 * time.Second
	readTimeout      = 30 * time.Second // for the whole body
)

var (
	errBusy        = kernel.Errorf(http.StatusServiceUnavailable, "busy", "Server busy, retry later.")
	errProjectBusy = kernel.Errorf(http.StatusTooManyRequests, "busy", "Too much data in flight for this project, retry later.")
	errReadTimeout = kernel.Errorf(http.StatusRequestTimeout, "timeout", "Request body not received in time.")
)

// projectBudget is one project's part of the budget, kept while it has requests in flight.
type projectBudget struct {
	sem  *semaphore.Weighted
	refs int
}

// charge is one request's share of the memory budget.
type charge struct {
	ctx     context.Context
	m       *Module
	w       http.ResponseWriter // for Retry-After
	project string
	budget  *projectBudget
	held    int64
}

func (m *Module) charge(ctx context.Context, w http.ResponseWriter, project string) *charge {
	c := &charge{ctx: ctx, m: m, w: w, project: project}
	m.memMu.Lock()
	defer m.memMu.Unlock()
	if c.budget = m.projectMem[c.project]; c.budget == nil {
		c.budget = &projectBudget{sem: semaphore.NewWeighted(projectMemBudget)}
		m.projectMem[c.project] = c.budget
	}
	c.budget.refs++
	return c
}

// take charges n bytes, waiting up to memWait: errProjectBusy when the project's part stays
// exhausted, errBusy when the whole budget does.
func (c *charge) take(n int64) error {
	ctx, cancel := context.WithTimeout(c.ctx, memWait)
	defer cancel()
	if c.budget.sem.Acquire(ctx, n) != nil {
		c.w.Header().Set("Retry-After", "1")
		return errProjectBusy
	}
	if c.m.mem.Acquire(ctx, n) != nil {
		c.budget.sem.Release(n)
		c.w.Header().Set("Retry-After", "2")
		return errBusy
	}
	c.held += n
	return nil
}

func (c *charge) give(n int64) {
	c.m.mem.Release(n)
	c.budget.sem.Release(n)
	c.held -= n
}

// release returns everything still charged, when the request is done.
func (c *charge) release() {
	c.give(c.held)
	c.m.memMu.Lock()
	defer c.m.memMu.Unlock()
	if c.budget.refs--; c.budget.refs == 0 {
		delete(c.m.projectMem, c.project)
	}
}

// decode charges for decoding payload, to be called before it; done returns that charge.
func (c *charge) decode(payload []byte) (done func(), err error) {
	if len(payload) > maxEventItem {
		return nil, errTooLarge
	}
	n := int64(len(payload)) * decodeFactor
	if err := c.take(n); err != nil {
		return nil, err
	}
	return func() { c.give(n) }, nil
}

// readBody reads the request body, which must arrive within readTimeout.
func (c *charge) readBody(r *http.Request, limit int64) ([]byte, error) {
	rc := http.NewResponseController(c.w)
	if err := rc.SetReadDeadline(time.Now().Add(readTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return nil, fmt.Errorf("set read deadline: %w", err)
	}
	b, err := readBody(r, limit, c)
	if err == nil {
		_ = rc.SetReadDeadline(time.Time{}) // else it cancels the request while the event is stored
	}
	return b, err
}

// charged charges every byte read from r.
type charged struct {
	r io.Reader
	c *charge
}

func (c *charged) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		if terr := c.c.take(int64(n)); terr != nil {
			return n, terr
		}
	}
	return n, err
}
