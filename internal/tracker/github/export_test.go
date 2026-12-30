package github

import (
	"context"
	"net/http"
	"time"
)

// SetNow overrides c's clock for tests, returning the previous func so the
// caller can restore it. Used to exercise blockerStateCacheTTL expiry in the
// blocker-state cache without sleeping in real time.
func (c *Client) SetNow(now func() time.Time) (prev func() time.Time) {
	prev = c.now
	c.now = now
	return prev
}

// ExtractBlockerNumbers exposes the body blocker parser to package tests.
func ExtractBlockerNumbers(body string) []string {
	var out []string
	for _, b := range extractBlockers(map[string]any{"body": body, "number": float64(0)}) {
		out = append(out, *b.ID)
	}
	return out
}

// SetHTTPTransport replaces c's HTTP transport, keeping its timeout. Call it
// before c is used from more than one goroutine.
func (c *Client) SetHTTPTransport(rt http.RoundTripper) {
	c.httpClient = &http.Client{Transport: rt, Timeout: c.httpClient.Timeout}
}

// OnWaitingForListing sets the function a board read of c calls as it
// starts waiting for the listing another read is taking (project mode).
// Call it before c is used from more than one goroutine.
func (c *Client) OnWaitingForListing(f func()) {
	c.proj.mu.Lock()
	c.proj.waitHook = f
	c.proj.mu.Unlock()
}

// ProjectLookup is a board read's lookup half for an unknown issue: the
// listing (a recent one serves), the issue's item in it, and the forget
// count the listing started at.
func (c *Client) ProjectLookup(ctx context.Context, number string) (int64, bool, uint64, error) {
	items, since, err := c.projectItemsSince(ctx, projectListMaxAge)
	if err != nil {
		return 0, false, 0, err
	}
	it, ok := findProjectItem(items, number)
	return it.itemID, ok, since, nil
}

// RememberListedItem is a board read's remember half.
func (c *Client) RememberListedItem(number string, itemID int64, since uint64) {
	c.rememberListedItem(number, itemID, since)
}

// KnownProjectItem reports issue number's known item on the board.
func (c *Client) KnownProjectItem(number string) (int64, bool) {
	c.proj.mu.Lock()
	defer c.proj.mu.Unlock()
	id, ok := c.proj.items[number]
	return id, ok
}
