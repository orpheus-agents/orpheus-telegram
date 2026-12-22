package dialog

import (
	"sync"
)

// Capacity is local to the single poller process. Count a reservation
// while creation is unconfirmed and while cancellation is pending.
type Capacity struct {
	mu     sync.Mutex
	owners map[int64]string
	counts map[string]int
}

func (c *Capacity) reserve(id int64, workflow string, limit int) (allowed, acquired bool) {
	if c == nil {
		return true, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owners == nil {
		c.owners = make(map[int64]string)
		c.counts = make(map[string]int)
	}
	if _, ok := c.owners[id]; ok {
		return true, false
	}
	if limit > 0 && c.counts[workflow] >= limit {
		return false, false
	}
	c.owners[id] = workflow
	c.counts[workflow]++
	return true, true
}

func (c *Capacity) release(id int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if owner, ok := c.owners[id]; ok {
		delete(c.owners, id)
		c.counts[owner]--
	}
}

func (c *Capacity) Reserved() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.owners)
}
