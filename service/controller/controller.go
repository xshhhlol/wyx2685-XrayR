package controller

import (
	"fmt"
	"reflect"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/task"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/routing"
	"github.com/xtls/xray-core/features/stats"

	"github.com/wyx2685/XrayR/api"
	"github.com/wyx2685/XrayR/api/newV2board"
	"github.com/wyx2685/XrayR/app/mydispatcher"
	"github.com/wyx2685/XrayR/common/limiter"
	"github.com/wyx2685/XrayR/common/mylego"
	"github.com/wyx2685/XrayR/common/rule"
	"github.com/wyx2685/XrayR/common/serverstatus"
)

type LimitInfo struct {
	end               int64
	currentSpeedLimit int
	originSpeedLimit  uint64
}

type Controller struct {
	// Publish node/tag and user-list changes together to the monitoring tasks.
	stateMu      sync.Mutex
	refreshMu    sync.Mutex
	reportMu     sync.Mutex
	closed       bool
	counters     map[trafficKey]*userCounters
	retired      map[trafficKey]*userCounters
	pending      *trafficBatch
	audit        rule.Queue
	trafficRetry retryWindow
	auditRetry   retryWindow
	onlineRetry  retryWindow

	plan         []bindingConfig
	active       []binding
	server       *core.Instance
	config       *Config
	clientInfo   api.ClientInfo
	apiClient    api.API
	nodeInfo     *api.NodeInfo
	Tag          string
	userList     *[]api.UserInfo
	tasks        []periodicTask
	limitedUsers map[api.UserInfo]LimitInfo
	warnedUsers  map[api.UserInfo]int
	panelType    string
	ibm          inbound.Manager
	obm          outbound.Manager
	stm          stats.Manager
	dispatcher   *mydispatcher.DefaultDispatcher
	startAt      time.Time
	logger       *log.Entry
}

type periodicTask struct {
	tag string
	*task.Periodic
}

// New return a Controller service with default parameters.
func New(server *core.Instance, api api.API, config *Config, panelType string) *Controller {
	logger := log.NewEntry(log.StandardLogger()).WithFields(log.Fields{
		"Host": api.Describe().APIHost,
		"Type": api.Describe().NodeType,
		"ID":   api.Describe().NodeID,
	})
	controller := &Controller{
		server:     server,
		config:     config,
		apiClient:  api,
		panelType:  panelType,
		ibm:        server.GetFeature(inbound.ManagerType()).(inbound.Manager),
		obm:        server.GetFeature(outbound.ManagerType()).(outbound.Manager),
		stm:        server.GetFeature(stats.ManagerType()).(stats.Manager),
		dispatcher: server.GetFeature(routing.DispatcherType()).(*mydispatcher.DefaultDispatcher),
		startAt:    time.Now(),
		logger:     logger,
	}

	return controller
}

// Start implement the Start() function of the service interface
func (c *Controller) Start() error {
	c.clientInfo = c.apiClient.Describe()
	if v2b, ok := c.apiClient.(*newV2board.APIClient); ok {
		v2b.DisableGetRule = c.config.DisableGetRule
		v2b.LocalREALITYTarget = !c.config.DisableLocalREALITYConfig && c.config.EnableREALITY && c.config.REALITYConfigs != nil
	}
	// First fetch Node Info
	newNodeInfo, err := c.apiClient.GetNodeInfo()
	if err != nil {
		return err
	}
	userInfo, err := c.apiClient.GetUserList()
	if err != nil {
		return err
	}
	if err := c.replaceBindings(newNodeInfo, userInfo, c.fetchRules()); err != nil {
		return err
	}
	c.logger.Printf("Loaded %d users", len(*userInfo))

	// Init AutoSpeedLimitConfig
	if c.config.AutoSpeedLimitConfig == nil {
		c.config.AutoSpeedLimitConfig = &AutoSpeedLimitConfig{0, 0, 0, 0}
	}
	if c.config.AutoSpeedLimitConfig.Limit > 0 {
		c.limitedUsers = make(map[api.UserInfo]LimitInfo)
		c.warnedUsers = make(map[api.UserInfo]int)
	}

	// Add periodic tasks
	c.tasks = append(c.tasks,
		periodicTask{
			tag: "node monitor",
			Periodic: &task.Periodic{
				Interval: time.Duration(c.config.UpdatePeriodic) * time.Second,
				Execute:  c.nodeInfoMonitor,
			}},
		periodicTask{
			tag: "user monitor",
			Periodic: &task.Periodic{
				Interval: time.Duration(c.config.UpdatePeriodic) * time.Second,
				Execute:  c.userInfoMonitor,
			}},
	)

	// Check cert service in need
	if c.nodeInfo.EnableTLS && !c.config.EnableREALITY {
		c.tasks = append(c.tasks, periodicTask{
			tag: "cert monitor",
			Periodic: &task.Periodic{
				Interval: time.Duration(c.config.UpdatePeriodic) * time.Second * 60,
				Execute:  c.certMonitor,
			}})
	}

	// Start periodic tasks
	for i := range c.tasks {
		c.logger.Printf("Start %s periodic task", c.tasks[i].tag)
		if err := c.tasks[i].Start(); err != nil {
			return err
		}
	}

	return nil
}

// Close implement the Close() function of the service interface
func (c *Controller) Close() error {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.reportMu.Lock()
	defer c.reportMu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	for i := range c.tasks {
		if c.tasks[i].Periodic != nil {
			if err := c.tasks[i].Periodic.Close(); err != nil {
				c.logger.Panicf("%s periodic task close failed: %s", c.tasks[i].tag, err)
			}
		}
	}

	if _, ok := c.apiClient.(*newV2board.APIClient); ok && c.userList != nil {
		tag, _, err := c.flushTraffic()
		if err != nil {
			c.logger.Warnf("Final traffic report: %v", err)
		}
		if err := c.flushAudit(tag); err != nil {
			c.logger.Warnf("Final audit report: %v", err)
		}
	}
	return nil
}

func (c *Controller) syncAliveList() {
	// Update alive user list
	if v2b, ok := c.apiClient.(*newV2board.APIClient); ok {
		if v, ok := c.dispatcher.Limiter.InboundInfo.Load(c.Tag); ok {
			inboundinfo := v.(*limiter.InboundInfo)
			inboundinfo.SetAliveList(v2b.AliveMap.Alive)
		}
	}
}

func (c *Controller) fetchRules() *[]api.DetectRule {
	if c.config.DisableGetRule {
		return nil
	}
	rules, err := c.apiClient.GetNodeRule()
	if err != nil {
		if err.Error() != api.RuleNotModified {
			c.logger.Printf("Get rule list failed: %s", err)
		}
		return nil
	}
	return rules
}

func (c *Controller) nodeInfoMonitor() (err error) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if c.closed {
		return nil
	}
	// delay to start
	if time.Since(c.startAt) < time.Duration(c.config.UpdatePeriodic)*time.Second {
		return nil
	}

	// A stale ETag or an unreachable panel must not hide a failed listener.
	c.stateMu.Lock()
	if err := c.repairListeners(); err != nil {
		c.logger.Warnf("Listener recovery failed: %v", err)
	}
	c.stateMu.Unlock()

	var nodeInfoChanged = true
	newNodeInfo, err := c.apiClient.GetNodeInfo()
	if err != nil {
		if err.Error() == api.NodeNotModified {
			nodeInfoChanged = false
			newNodeInfo = c.nodeInfo
		} else {
			c.logger.Print(err)
			return nil
		}
	}
	// Discard conditional validators if the paired snapshot could not be applied.
	applied := false
	if panel, ok := c.apiClient.(*newV2board.APIClient); ok {
		defer func() {
			if !applied {
				panel.InvalidateSnapshot()
			}
		}()
	}
	if newNodeInfo.Port == 0 {
		c.logger.Warn("Ignoring invalid server port")
		return nil
	}
	// Update User
	var usersChanged = true
	newUserInfo, err := c.apiClient.GetUserList()

	// A reload can replace the limiter. Publish to the active tag on return.
	defer c.syncAliveList()
	if err != nil {
		if err.Error() == api.UserNotModified {
			usersChanged = false
			newUserInfo = c.userList
		} else {
			c.logger.Print(err)
			return nil
		}
	}

	rules := c.fetchRules()
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if nodeInfoChanged && !reflect.DeepEqual(c.nodeInfo, newNodeInfo) {
		if err := c.replaceBindings(newNodeInfo, newUserInfo, rules); err != nil {
			c.logger.Warnf("Node configuration rejected: %v", err)
			return nil
		}
		applied = true
		return nil
	}
	if len(c.active) == 0 {
		return nil
	}
	if rules != nil {
		_ = c.UpdateRule(c.Tag, *rules)
	}
	if usersChanged {
		deleted, added, updated := compareUserList(c.userList, newUserInfo)
		// Validate replacement credentials before deleting the old ones.
		accounts, err := c.prepareUsers(&added)
		if err != nil {
			c.logger.Print(err)
			return nil
		}
		if len(deleted) > 0 {
			emails := make([]string, 0, len(deleted))
			for _, u := range deleted {
				emails = append(emails, c.buildUserTag(&u))
			}
			if err := c.removeUsers(emails, c.Tag); err != nil {
				c.logger.Print(err)
				return nil
			}
			c.dispatcher.Limiter.RemoveUsers(c.Tag, emails)
			c.retire(c.Tag, deleted)
		}
		if len(added) > 0 {
			if err := addUsers(c.active[0].in, accounts); err != nil {
				c.logger.Print(err)
				return nil
			}
		}
		// Keep existing sessions for a limits-only change.
		if len(updated) > 0 || len(added) > 0 {
			if len(updated) > 0 && (len(c.warnedUsers) > 0 || len(c.limitedUsers) > 0) {
				// A previous temporary cap must never restore the old subscription.
				changed := make(map[int]bool, len(updated))
				for _, user := range updated {
					changed[user.UID] = true
				}
				for old := range c.limitedUsers {
					if changed[old.UID] {
						delete(c.limitedUsers, old)
					}
				}
				for old := range c.warnedUsers {
					if changed[old.UID] {
						delete(c.warnedUsers, old)
					}
				}
			}
			limits := append(added, updated...)
			if err := c.UpdateInboundLimiter(c.Tag, &limits); err != nil {
				c.logger.Print(err)
				return nil
			}
		}
		if len(deleted)+len(added)+len(updated) > 0 {
			c.logger.Printf("Users removed=%d added=%d limits=%d", len(deleted), len(added), len(updated))
		}
	}
	applied = true
	c.userList = newUserInfo
	return nil
}

func (c *Controller) prepareUsers(userInfo *[]api.UserInfo) ([]*protocol.MemoryUser, error) {
	if len(*userInfo) == 0 {
		return nil, nil
	}
	nodeInfo := c.nodeInfo
	var users []*protocol.User
	switch nodeInfo.NodeType {
	case "V2ray", "Vmess", "Vless":
		if nodeInfo.NodeType == "Vless" || (nodeInfo.NodeType == "V2ray" && nodeInfo.EnableVless) {
			users = c.buildVlessUser(userInfo)
		} else {
			users = c.buildVmessUser(userInfo)
		}
	case "Trojan":
		users = c.buildTrojanUser(userInfo)
	case "Shadowsocks":
		users = c.buildSSUser(userInfo, nodeInfo.CypherMethod)
	case "Shadowsocks-Plugin":
		users = c.buildSSPluginUser(userInfo)
	default:
		return nil, fmt.Errorf("unsupported node type: %s", nodeInfo.NodeType)
	}

	accounts := make([]*protocol.MemoryUser, len(users))
	for i, item := range users {
		if item == nil {
			return nil, fmt.Errorf("invalid user credentials for UID %d", (*userInfo)[i].UID)
		}
		account, err := item.ToMemoryUser()
		if err != nil {
			return nil, fmt.Errorf("invalid user account for UID %d", (*userInfo)[i].UID)
		}
		accounts[i] = account
	}
	return accounts, nil
}

func compareUserList(old, next *[]api.UserInfo) (deleted, added, updated []api.UserInfo) {
	// Only credentials and the identity belong in the key. Policy updates
	// must not remove/re-add the account and disconnect a paying user.
	key := func(u api.UserInfo) api.UserInfo {
		u.DeviceLimit, u.SpeedLimit = 0, 0
		return u
	}
	// The common case only needs a UID -> index map. Some panel adapters
	// issue several identities for one UID, so index those separately.
	remaining := make(map[int]int, len(*old))
	var extra map[api.UserInfo]int
	for i, u := range *old {
		if _, exists := remaining[u.UID]; exists {
			if extra == nil {
				extra = make(map[api.UserInfo]int)
			}
			extra[key(u)] = i
		} else {
			remaining[u.UID] = i
		}
	}
	for _, u := range *next {
		i, ok := remaining[u.UID]
		if ok && key((*old)[i]) == key(u) {
			delete(remaining, u.UID)
		} else if i, ok = extra[key(u)]; ok {
			delete(extra, key(u))
		} else {
			added = append(added, u)
			continue
		}
		if (*old)[i] != u {
			updated = append(updated, u)
		}
	}
	for _, i := range remaining {
		deleted = append(deleted, (*old)[i])
	}
	for _, i := range extra {
		deleted = append(deleted, (*old)[i])
	}
	return
}

func limitUser(c *Controller, user api.UserInfo, silentUsers *[]api.UserInfo) {
	c.limitedUsers[user] = LimitInfo{
		end:               time.Now().Unix() + int64(c.config.AutoSpeedLimitConfig.LimitDuration*60),
		currentSpeedLimit: c.config.AutoSpeedLimitConfig.LimitSpeed,
		originSpeedLimit:  user.SpeedLimit,
	}
	c.logger.Printf("Limit User: %s Speed: %d End: %s", c.buildUserTag(&user), c.config.AutoSpeedLimitConfig.LimitSpeed, time.Unix(c.limitedUsers[user].end, 0).Format("01-02 15:04:05"))
	user.SpeedLimit = uint64((c.config.AutoSpeedLimitConfig.LimitSpeed * 1000000) / 8)
	*silentUsers = append(*silentUsers, user)
}

func (c *Controller) collectTraffic() (string, []api.UserTraffic, []trafficSample) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()

	// Unlock users
	if c.config.AutoSpeedLimitConfig.Limit > 0 && len(c.limitedUsers) > 0 {

		toReleaseUsers := make([]api.UserInfo, 0)
		for user, limitInfo := range c.limitedUsers {
			if time.Now().Unix() > limitInfo.end {
				user.SpeedLimit = limitInfo.originSpeedLimit
				toReleaseUsers = append(toReleaseUsers, user)
				c.logger.Printf("User: %s Speed: %d End: nil (Unlimit)", c.buildUserTag(&user), user.SpeedLimit)
				delete(c.limitedUsers, user)

			}
		}
		if len(toReleaseUsers) > 0 {
			if err := c.UpdateInboundLimiter(c.Tag, &toReleaseUsers); err != nil {
				c.logger.Print(err)
			}
		}
	}

	// Get User traffic
	var userTraffic []api.UserTraffic
	var samples []trafficSample
	AutoSpeedLimit := int64(c.config.AutoSpeedLimitConfig.Limit)
	UpdatePeriodic := int64(c.config.UpdatePeriodic)
	limitedUsers := make([]api.UserInfo, 0)
	for _, user := range *c.userList {
		key := trafficKey{c.Tag, user.Email, user.UID}
		if len(c.retired) > 0 {
			delete(c.retired, key)
		}
		pair := c.countersFor(key)
		pair.quiet = 0
		upload, download := pair.read(c.stm, 0), pair.read(c.stm, 1)
		up, down := upload.bytes, download.bytes
		if up > 0 || down > 0 {
			// Over speed users
			if AutoSpeedLimit > 0 {
				if down > AutoSpeedLimit*1000000*UpdatePeriodic/8 || up > AutoSpeedLimit*1000000*UpdatePeriodic/8 {
					if _, ok := c.limitedUsers[user]; !ok {
						if c.config.AutoSpeedLimitConfig.WarnTimes == 0 {
							limitUser(c, user, &limitedUsers)
						} else {
							c.warnedUsers[user] += 1
							if c.warnedUsers[user] > c.config.AutoSpeedLimitConfig.WarnTimes {
								limitUser(c, user, &limitedUsers)
								delete(c.warnedUsers, user)
							}
						}
					}
				} else {
					delete(c.warnedUsers, user)
				}
			}
			userTraffic = append(userTraffic, api.UserTraffic{
				UID:      user.UID,
				Email:    user.Email,
				Upload:   up,
				Download: down})

			if up > 0 {
				samples = append(samples, upload)
			}
			if down > 0 {
				samples = append(samples, download)
			}
		} else {
			delete(c.warnedUsers, user)
		}
	}
	if len(limitedUsers) > 0 {
		if err := c.UpdateInboundLimiter(c.Tag, &limitedUsers); err != nil {
			c.logger.Print(err)
		}
	}

	userTraffic, samples = c.collectRetired(userTraffic, samples)
	return c.Tag, userTraffic, samples
}

func (c *Controller) userInfoMonitor() (err error) {
	c.reportMu.Lock()
	defer c.reportMu.Unlock()
	if c.closed {
		return nil
	}
	// delay to start
	if time.Since(c.startAt) < time.Duration(c.config.UpdatePeriodic)*time.Second {
		return nil
	}

	// UniProxy does not implement a node status endpoint.
	if _, ok := c.apiClient.(*newV2board.APIClient); !ok {
		// Get server status
		CPU, Mem, Disk, Uptime, err := serverstatus.GetSystemInfo()
		if err != nil {
			c.logger.Print(err)
		}
		err = c.apiClient.ReportNodeStatus(
			&api.NodeStatus{
				CPU:    CPU,
				Mem:    Mem,
				Disk:   Disk,
				Uptime: Uptime,
			})
		if err != nil {
			c.logger.Print(err)
		}

	}
	c.stateMu.Lock()
	tag := c.Tag
	c.stateMu.Unlock()
	var userTraffic []api.UserTraffic
	if c.trafficRetry.ready() {
		tag, userTraffic, err = c.flushTraffic()
		c.finishReport(&c.trafficRetry, err)
	}

	// Report Online info
	if onlineDevice, err := c.GetOnlineDevice(tag); err != nil {
		c.logger.Print(err)
	} else if len(*onlineDevice) > 0 {
		// Only report user has traffic > 100kb to allow ping test
		var result []api.OnlineUser
		var nocountUID = make(map[int]struct{})
		for _, traffic := range userTraffic {
			total := traffic.Upload + traffic.Download
			if total < int64(c.config.DeviceOnlineMinTraffic*1000) {
				nocountUID[traffic.UID] = struct{}{}
			}
		}
		for _, online := range *onlineDevice {
			if _, ok := nocountUID[online.UID]; !ok {
				result = append(result, online)
			}
		}

		if c.onlineRetry.ready() {
			c.finishReport(&c.onlineRetry, c.apiClient.ReportNodeOnlineUsers(&result))
		}
	}
	if c.auditRetry.ready() {
		c.finishReport(&c.auditRetry, c.flushAudit(tag))
	}
	return nil
}

// Check Cert
func (c *Controller) certMonitor() error {
	c.stateMu.Lock()
	tlsEnabled := c.nodeInfo.EnableTLS
	c.stateMu.Unlock()
	if tlsEnabled && !c.config.EnableREALITY && c.config.CertConfig != nil {
		switch c.config.CertConfig.CertMode {
		case "dns", "http", "tls":
			lego, err := mylego.New(c.config.CertConfig)
			if err != nil {
				c.logger.Print(err)
			}
			// Xray-core supports the OcspStapling certification hot renew
			_, _, _, err = lego.RenewCert()
			if err != nil {
				c.logger.Print(err)
			}
		}
	}
	return nil
}
