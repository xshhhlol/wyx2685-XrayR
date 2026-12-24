package controller

import (
	"crypto/rand"
	"fmt"
	"time"

	"github.com/wyx2685/XrayR/api"
	"github.com/wyx2685/XrayR/api/newV2board"
	"github.com/xtls/xray-core/features/stats"
)

type trafficKey struct {
	tag, email string
	uid        int
}

type userCounters struct {
	names    [2]string
	counters [2]stats.Counter
	quiet    int
}

func (c *Controller) countersFor(key trafficKey) *userCounters {
	if entry := c.counters[key]; entry != nil {
		return entry
	}
	if c.counters == nil {
		c.counters = make(map[trafficKey]*userCounters, len(*c.userList))
	}
	prefix := fmt.Sprintf("user>>>%s|%s|%d>>>traffic>>>", key.tag, key.email, key.uid)
	entry := &userCounters{names: [2]string{prefix + "uplink", prefix + "downlink"}}
	c.counters[key] = entry
	return entry
}

func (u *userCounters) read(m stats.Manager, i int) trafficSample {
	// The dispatcher creates counters on first use. Never cache a miss.
	if u.counters[i] == nil {
		u.counters[i] = m.GetCounter(u.names[i])
	}
	if v := u.counters[i]; v != nil {
		return trafficSample{v, v.Value()}
	}
	return trafficSample{}
}

// Keep removed identities visible to the reporter while connections drain.
// A failed/in-flight POST still owns its exact counters until acknowledgement.
func (c *Controller) retire(tag string, users []api.UserInfo) {
	if c.retired == nil {
		c.retired = make(map[trafficKey]*userCounters)
	}
	for _, user := range users {
		key := trafficKey{tag, user.Email, user.UID}
		c.retired[key] = c.countersFor(key)
		delete(c.warnedUsers, user)
		delete(c.limitedUsers, user)
	}
}

func (c *Controller) collectRetired(rows []api.UserTraffic, samples []trafficSample) ([]api.UserTraffic, []trafficSample) {
	for key, entry := range c.retired {
		up, down := entry.read(c.stm, 0), entry.read(c.stm, 1)
		if up.bytes == 0 && down.bytes == 0 {
			entry.quiet++
			if entry.quiet >= 2 {
				for i, v := range entry.counters {
					if v != nil && c.stm.GetCounter(entry.names[i]) == v {
						_ = c.stm.UnregisterCounter(entry.names[i])
					}
				}
				delete(c.counters, key)
				delete(c.retired, key)
			}
			continue
		}
		entry.quiet = 0
		rows = append(rows, api.UserTraffic{UID: key.uid, Email: key.email, Upload: up.bytes, Download: down.bytes})
		if up.bytes > 0 {
			samples = append(samples, up)
		}
		if down.bytes > 0 {
			samples = append(samples, down)
		}
	}
	return rows, samples
}

type trafficBatch struct {
	id      string
	rows    []api.UserTraffic
	samples []trafficSample
}

// A report that may have been accepted must be replayed unchanged before any
// new bytes are sampled. The panel deduplicates the ID, not the user totals.
func (c *Controller) sendPending(client *newV2board.APIClient) error {
	batch := c.pending
	if batch == nil {
		return nil
	}
	if err := client.ReportTrafficBatch(batch.id, batch.rows); err != nil {
		return err
	}
	acknowledge(batch.samples)
	c.pending = nil
	return nil
}

func acknowledge(samples []trafficSample) {
	for _, sample := range samples {
		sample.counter.Add(-sample.bytes)
	}
}

func (c *Controller) flushTraffic() (string, []api.UserTraffic, error) {
	if v, ok := c.apiClient.(*newV2board.APIClient); ok && c.pending != nil {
		if err := c.sendPending(v); err != nil {
			c.stateMu.Lock()
			tag := c.Tag
			c.stateMu.Unlock()
			return tag, nil, err
		}
	}
	tag, rows, samples := c.collectTraffic()
	return tag, rows, c.reportTraffic(rows, samples)
}

func (c *Controller) flushAudit(tag string) error {
	if client, ok := c.apiClient.(*newV2board.APIClient); ok {
		// Bound the work per tick even when new events keep arriving.
		sent := 0
		for i := 0; i < 9; i++ {
			id, batch, dropped := c.audit.Batch(newV2board.VisitBatchSize)
			if dropped > 0 {
				c.logger.Warnf("Audit queue full, dropped %d events", dropped)
			}
			if len(batch) == 0 {
				break
			}
			if err := client.ReportVisitBatch(id, batch); err != nil {
				return err
			}
			sent += len(batch)
			c.audit.Confirm(id)
		}
		if sent > 0 {
			c.logger.Infof("Panel confirmed %d rejected requests", sent)
		}
		return nil
	}
	records, err := c.GetDetectResult(tag)
	if err != nil || len(*records) == 0 {
		return err
	}
	return c.apiClient.ReportIllegal(records)
}

// Back off failed reporting channels independently; one unavailable endpoint
// must not delay unrelated counters or block user revocation.
type retryWindow struct {
	next     time.Time
	failures int
}

func (w *retryWindow) ready() bool { return !time.Now().Before(w.next) }
func (c *Controller) finishReport(w *retryWindow, err error) {
	if err == nil {
		*w = retryWindow{}
		return
	}
	w.failures++
	delay := time.Duration(min(300, max(1, c.config.UpdatePeriodic)*(1<<min(w.failures-1, 6)))) * time.Second
	w.next = time.Now().Add(delay)
	if w.failures == 1 || w.failures%10 == 0 {
		c.logger.Warnf("Report failed (%d), retry in %s: %v", w.failures, delay, err)
	}
}

func (c *Controller) newTrafficBatch(rows []api.UserTraffic, samples []trafficSample) {
	c.pending = &trafficBatch{id: rand.Text(), rows: rows, samples: samples}
}
