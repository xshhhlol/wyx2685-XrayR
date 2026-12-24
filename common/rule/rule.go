// Package rule controls blocking and audit records.
package rule

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wyx2685/XrayR/api"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
)

type Manager struct {
	InboundRule *sync.Map
	queues      sync.Map
	mu          sync.Mutex
	legacy      map[string]map[api.DetectResult]struct{}
}

func New() *Manager {
	return &Manager{InboundRule: new(sync.Map), legacy: make(map[string]map[api.DetectResult]struct{})}
}

func (r *Manager) Attach(tag string, q *Queue) { r.queues.Store(tag, q) }
func (r *Manager) Remove(tag string) {
	r.InboundRule.Delete(tag)
	r.queues.Delete(tag)
	r.mu.Lock()
	delete(r.legacy, tag)
	r.mu.Unlock()
}

func (r *Manager) UpdateRule(tag string, rules []api.DetectRule) error {
	if len(rules) == 0 {
		r.InboundRule.Delete(tag)
	} else {
		r.InboundRule.Store(tag, rules)
	}
	return nil
}

// Other panel protocols expect unique (uid, rule) pairs per reporting window.
func (r *Manager) GetDetectResult(tag string) (*[]api.DetectResult, error) {
	r.mu.Lock()
	records := r.legacy[tag]
	delete(r.legacy, tag)
	r.mu.Unlock()
	out := make([]api.DetectResult, 0, len(records))
	for record := range records {
		out = append(out, record)
	}
	return &out, nil
}

func (r *Manager) DetectInbound(in *session.Inbound, dest net.Destination) bool {
	if in == nil || in.User == nil {
		return false
	}
	value, ok := r.InboundRule.Load(in.Tag)
	if !ok {
		return false
	}
	return r.detect(value.([]api.DetectRule), in.Tag, dest.String(), in.User.Email, in.Source.Address, dest.Address)
}

func (r *Manager) Detect(tag, destination, email string) bool {
	value, ok := r.InboundRule.Load(tag)
	return ok && r.detect(value.([]api.DetectRule), tag, destination, email, nil, nil)
}

func (r *Manager) detect(rules []api.DetectRule, tag, destination, email string, source, target net.Address) bool {
	for _, rule := range rules {
		if !rule.Pattern.MatchString(destination) {
			continue
		}
		uid, err := strconv.Atoi(email[strings.LastIndexByte(email, '|')+1:])
		if err != nil || uid <= 0 {
			return true
		}
		record := api.DetectResult{UID: uid, RuleID: rule.ID}
		if value, ok := r.queues.Load(tag); ok {
			// Keep existing regexp semantics on the full network:host:port string.
			// Only the host and matched text are sent, never the account or payload.
			record.Destination = destination
			if target != nil {
				record.Destination = target.String()
			}
			if source != nil && source.Family().IsIP() {
				record.Source = source.String()
			}
			record.Hit = strings.Clone(rule.Pattern.FindString(destination))
			record.Time = time.Now().Unix()
			value.(*Queue).add(record)
		} else if rule.ID != -1 {
			r.mu.Lock()
			if r.legacy[tag] == nil {
				r.legacy[tag] = make(map[api.DetectResult]struct{})
			}
			r.legacy[tag][record] = struct{}{}
			r.mu.Unlock()
		}
		return true
	}
	return false
}
