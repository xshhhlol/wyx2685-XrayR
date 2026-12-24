package limiter

import (
	"context"
	"io"
	"sync"

	"github.com/xtls/xray-core/common/session"
)

// Keep only currently routed links. Account credentials and rate policy have
// separate lifetimes: changing a quota does not revoke an authenticated link.
type connections struct {
	mu     sync.Mutex
	closed bool
	byUser map[string]map[*activeLink]struct{}
}

type activeLink struct {
	cancel context.CancelFunc
	conn   io.Closer
}

func (l *Limiter) Track(ctx context.Context, in *session.Inbound) (context.Context, func(), bool) {
	if in == nil || in.User == nil || in.User.Email == "" {
		return ctx, nil, true
	}
	// Patched VLESS inbounds already revoke the entire authenticated
	// connection, including all of its multiplexed streams.
	if owner, ok := in.User.Account.(interface{ SessionLifetime() context.Context }); ok {
		if life := owner.SessionLifetime(); life != nil {
			return ctx, nil, life.Err() == nil
		}
	}
	v, ok := l.InboundInfo.Load(in.Tag)
	if !ok {
		return ctx, nil, true
	}
	info := v.(*InboundInfo)
	email := in.User.Email
	pool := &info.sessions
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if _, ok := info.UserInfo.Load(email); !ok || pool.closed {
		return ctx, nil, false
	}
	child, cancel := context.WithCancel(ctx)
	link := &activeLink{cancel: cancel, conn: in.Conn}
	if pool.byUser == nil {
		pool.byUser = make(map[string]map[*activeLink]struct{})
	}
	links := pool.byUser[email]
	if links == nil {
		links = make(map[*activeLink]struct{})
		pool.byUser[email] = links
	}
	links[link] = struct{}{}
	return child, func() {
		pool.mu.Lock()
		// A new registration may already exist under the same email.
		if _, ok := links[link]; ok {
			delete(links, link)
			if len(links) == 0 {
				delete(pool.byUser, email)
			}
		}
		pool.mu.Unlock()
		cancel()
	}, true
}

func (pool *connections) revoke(emails []string, all bool) {
	pool.mu.Lock()
	var closing []*activeLink
	drain := func(email string) {
		links := pool.byUser[email]
		for link := range links {
			closing = append(closing, link)
		}
		clear(links)
		delete(pool.byUser, email)
	}
	if all {
		pool.closed = true
		for email := range pool.byUser {
			drain(email)
		}
	} else {
		for _, email := range emails {
			drain(email)
		}
	}
	pool.mu.Unlock()
	for _, link := range closing {
		link.cancel()
		if link.conn != nil {
			_ = link.conn.Close()
		}
	}
}
