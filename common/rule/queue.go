package rule

import (
	"crypto/rand"
	"sync"

	"github.com/wyx2685/XrayR/api"
)

// One queue per controller, even when the inbound tag changes. Only the
// reporting task consumes it. Producers must never block on panel I/O.
const queueLimit = 16384

type Queue struct {
	mu        sync.Mutex
	events    []api.DetectResult
	batchID   string
	batchSize int
	dropped   int
}

func (q *Queue) add(e api.DetectResult) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.events) >= queueLimit {
		q.dropped++
		return
	}
	q.events = append(q.events, e)
}

// Batch freezes the prefix until the panel acknowledges it.
func (q *Queue) Batch(limit int) (string, []api.DetectResult, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.batchSize == 0 && len(q.events) > 0 {
		q.batchSize = min(limit, len(q.events))
		q.batchID = rand.Text()
	}
	dropped := q.dropped
	q.dropped = 0
	return q.batchID, q.events[:q.batchSize:q.batchSize], dropped
}

func (q *Queue) Confirm(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.batchID != id {
		return
	}
	clear(q.events[:q.batchSize])
	q.events = q.events[q.batchSize:]
	if len(q.events) == 0 {
		q.events = nil
	}
	q.batchID = ""
	q.batchSize = 0
}
