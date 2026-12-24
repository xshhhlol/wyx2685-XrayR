// Package limiter is to control the links that go into the dispatcher
package limiter

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eko/gocache/lib/v4/cache"
	"github.com/eko/gocache/lib/v4/marshaler"
	"github.com/eko/gocache/lib/v4/store"
	goCacheStore "github.com/eko/gocache/store/go_cache/v4"
	redisStore "github.com/eko/gocache/store/redis/v4"
	goCache "github.com/patrickmn/go-cache"
	"github.com/redis/go-redis/v9"
	log "github.com/sirupsen/logrus"
	"github.com/wyx2685/XrayR/api"
	"golang.org/x/time/rate"
)

type UserInfo struct {
	UID         int
	policy      *speedPolicy
	DeviceLimit int
}

type device struct {
	uid int
	ip  string
}

type InboundInfo struct {
	sessions       connections
	splice         bool
	Tag            string
	NodeSpeedLimit uint64
	UserInfo       *sync.Map // Key: Email value: UserInfo
	onlineMu       sync.Mutex
	online         map[device]struct{}
	previous       map[device]struct{}
	GlobalLimit    struct {
		config         *GlobalDeviceLimitConfig
		globalOnlineIP *marshaler.Marshaler
	}
	aliveList atomic.Value // immutable map[int]int, UID to active IP count

}

// SetAliveList publishes a new read-only snapshot to connection handlers.
func (i *InboundInfo) SetAliveList(alive map[int]int) {
	i.aliveList.Store(alive)
}

type Limiter struct {
	held        sync.Map
	InboundInfo *sync.Map // Key: Tag, Value: *InboundInfo
}

func New() *Limiter {
	return &Limiter{
		InboundInfo: new(sync.Map),
	}
}

func (l *Limiter) AddInboundLimiter(tag string, nodeSpeedLimit uint64, userList *[]api.UserInfo, globalLimit *GlobalDeviceLimitConfig) error {
	return l.AddInboundWithSplice(tag, nodeSpeedLimit, userList, globalLimit, false)
}

func (l *Limiter) AddInboundWithSplice(tag string, nodeSpeedLimit uint64, userList *[]api.UserInfo, globalLimit *GlobalDeviceLimitConfig, enable bool) error {
	inboundInfo := &InboundInfo{
		Tag:            tag,
		NodeSpeedLimit: nodeSpeedLimit,
		splice:         enable && nodeSpeedLimit == 0,

		online: make(map[device]struct{}),
	}

	if globalLimit != nil && globalLimit.Enable {
		inboundInfo.GlobalLimit.config = globalLimit

		// init local store
		gs := goCacheStore.NewGoCache(goCache.New(time.Duration(globalLimit.Expiry)*time.Second, 1*time.Minute))

		// init redis store
		rs := redisStore.NewRedis(redis.NewClient(
			&redis.Options{
				Network:  globalLimit.RedisNetwork,
				Addr:     globalLimit.RedisAddr,
				Username: globalLimit.RedisUsername,
				Password: globalLimit.RedisPassword,
				DB:       globalLimit.RedisDB,
			}),
			store.WithExpiration(time.Duration(globalLimit.Expiry)*time.Second))

		// init chained cache. First use local go-cache, if go-cache is nil, then use redis cache
		cacheManager := cache.NewChain[any](
			cache.New[any](gs), // go-cache is priority
			cache.New[any](rs),
		)
		inboundInfo.GlobalLimit.globalOnlineIP = marshaler.New(cacheManager)
	}

	inboundInfo.UserInfo = new(sync.Map)
	inboundInfo.updateUsers(*userList)
	l.InboundInfo.Store(tag, inboundInfo)
	return nil
}

// A policy belongs to one user, not one connection or polling window.
// Replacing its bucket updates existing links too, including unlimited links.
type speedPolicy struct {
	bucket atomic.Pointer[rate.Limiter]
	splice bool
}

func (p *speedPolicy) AllowSplice() bool { return p.splice && p.bucket.Load() == nil }

func (in *InboundInfo) updateUsers(users []api.UserInfo) {
	for _, u := range users {
		email := fmt.Sprintf("%s|%s|%d", in.Tag, u.Email, u.UID)
		var policy *speedPolicy
		if old, ok := in.UserInfo.Load(email); ok {
			policy = old.(UserInfo).policy
		} else {
			policy = &speedPolicy{splice: in.splice}
		}
		limit := determineRate(in.NodeSpeedLimit, u.SpeedLimit)
		if limit == 0 {
			policy.bucket.Store(nil)
		} else if b := policy.bucket.Load(); b == nil || b.Limit() != rate.Limit(limit) {
			policy.bucket.Store(rate.NewLimiter(rate.Limit(limit), int(limit)))
		}
		in.UserInfo.Store(email, UserInfo{UID: u.UID, DeviceLimit: u.DeviceLimit, policy: policy})
	}
}
func (l *Limiter) UpdateInboundLimiter(tag string, users *[]api.UserInfo) error {
	v, ok := l.InboundInfo.Load(tag)
	if !ok {
		return fmt.Errorf("no such inbound in limiter: %s", tag)
	}
	v.(*InboundInfo).updateUsers(*users)
	return nil
}

func (l *Limiter) DeleteInboundLimiter(tag string) error {
	if v, ok := l.InboundInfo.LoadAndDelete(tag); ok {
		v.(*InboundInfo).sessions.revoke(nil, true)
	}
	return nil
}

func (l *Limiter) RemoveUsers(tag string, emails []string) {
	if v, ok := l.InboundInfo.Load(tag); ok {
		in := v.(*InboundInfo)
		for _, email := range emails {
			in.UserInfo.Delete(email)

		}
		in.sessions.revoke(emails, false)
	}
}

// Rotate a complete window, including an empty one. Readers cannot insert
// into the detached map, and the previous window expires on the next poll.
func (l *Limiter) GetOnlineDevice(tag string) (*[]api.OnlineUser, error) {
	v, ok := l.InboundInfo.Load(tag)
	if !ok {
		return nil, fmt.Errorf("no such inbound in limiter: %s", tag)
	}
	in := v.(*InboundInfo)
	in.onlineMu.Lock()
	window := in.online
	in.previous = window
	in.online = make(map[device]struct{}, len(window))

	in.onlineMu.Unlock()
	out := make([]api.OnlineUser, 0, len(window))
	for key := range window {
		out = append(out, api.OnlineUser{UID: key.uid, IP: key.ip})
	}
	return &out, nil
}

func (in *InboundInfo) allowDevice(key device, limit int) bool {
	in.onlineMu.Lock()
	defer in.onlineMu.Unlock()
	if _, ok := in.online[key]; ok {
		return true
	}
	if limit > 0 {
		alive, _ := in.aliveList.Load().(map[int]int)
		if _, known := in.previous[key]; !known && alive[key.uid] >= limit {
			return false
		}
	}
	in.online[key] = struct{}{}

	return true
}

// Hold prevents new links from bypassing policies during listener publication.
func (l *Limiter) Hold(tag string) func() {
	l.held.Store(tag, struct{}{})
	return func() { l.held.Delete(tag) }
}

func (l *Limiter) GetUserBucket(tag, email, ip string, isSourceTCP bool) (*speedPolicy, bool, bool) {
	if _, pending := l.held.Load(tag); pending {
		return nil, false, true
	}
	value, ok := l.InboundInfo.Load(tag)
	if !ok {
		return nil, false, false
	}
	info := value.(*InboundInfo)
	raw, ok := info.UserInfo.Load(email)
	if !ok {
		return nil, false, false
	}
	u := raw.(UserInfo)
	if isSourceTCP && !info.allowDevice(device{u.UID, ip}, u.DeviceLimit) {
		return nil, false, true
	}
	if cfg := info.GlobalLimit.config; cfg != nil && cfg.Enable && globalLimit(info, email, u.UID, ip, u.DeviceLimit) {
		return nil, false, true
	}
	return u.policy, true, false
}

// Global device limit
func globalLimit(inboundInfo *InboundInfo, email string, uid int, ip string, deviceLimit int) bool {

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(inboundInfo.GlobalLimit.config.Timeout)*time.Second)
	defer cancel()

	// reformat email for unique key
	uniqueKey := strings.Replace(email, inboundInfo.Tag, strconv.Itoa(deviceLimit), 1)

	v, err := inboundInfo.GlobalLimit.globalOnlineIP.Get(ctx, uniqueKey, new(map[string]int))
	if err != nil {
		if _, ok := err.(*store.NotFound); ok {
			// If the email is a new device
			go pushIP(inboundInfo, uniqueKey, &map[string]int{ip: uid})
		} else {
			log.Error("cache service", err)
		}
		return false
	}

	ipMap := v.(*map[string]int)
	// Reject device reach limit directly
	if deviceLimit > 0 && len(*ipMap) > deviceLimit {
		return true
	}

	// If the ip is not in cache
	if _, ok := (*ipMap)[ip]; !ok {
		(*ipMap)[ip] = uid
		go pushIP(inboundInfo, uniqueKey, ipMap)
	}

	return false
}

// push the ip to cache
func pushIP(inboundInfo *InboundInfo, uniqueKey string, ipMap *map[string]int) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(inboundInfo.GlobalLimit.config.Timeout)*time.Second)
	defer cancel()

	if err := inboundInfo.GlobalLimit.globalOnlineIP.Set(ctx, uniqueKey, ipMap); err != nil {
		log.Error("cache service", err)
	}
}

// determineRate returns the minimum non-zero rate
func determineRate(nodeLimit, userLimit uint64) (limit uint64) {
	if nodeLimit == 0 || userLimit == 0 {
		if nodeLimit > userLimit {
			return nodeLimit
		} else if nodeLimit < userLimit {
			return userLimit
		} else {
			return 0
		}
	} else {
		if nodeLimit > userLimit {
			return userLimit
		} else if nodeLimit < userLimit {
			return nodeLimit
		} else {
			return nodeLimit
		}
	}
}
