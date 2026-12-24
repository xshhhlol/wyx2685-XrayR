package newV2board

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/bitly/go-simplejson"
	"github.com/go-resty/resty/v2"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/infra/conf"

	"github.com/wyx2685/XrayR/api"
)

// APIClient create an api client to the panel.
type APIClient struct {
	client             *resty.Client
	APIHost            string
	NodeID             int
	Key                string
	NodeType           string
	EnableVless        bool
	VlessFlow          string
	SpeedLimit         float64
	DeviceLimit        int
	LocalRuleList      []api.DetectRule
	DisableGetRule     bool
	LocalREALITYTarget bool
	rules              atomic.Pointer[[]api.DetectRule]
	eTags              map[string]string
	AliveMap           *AliveMap
}

// New create an api instance
func New(apiConfig *api.Config) *APIClient {
	client := resty.New()
	// Resty uses capped exponential backoff with jitter. Retry reads only.
	// Reports are retried by the controller with the original batch ID.
	client.SetRetryCount(2).SetRetryWaitTime(300 * time.Millisecond).SetRetryMaxWaitTime(3 * time.Second)
	client.AddRetryCondition(func(r *resty.Response, err error) bool {
		return r != nil && r.Request != nil && r.Request.Method == "GET" &&
			(err != nil || r.StatusCode() == 429 || r.StatusCode() >= 500)
	})
	if apiConfig.Timeout > 0 {
		client.SetTimeout(time.Duration(apiConfig.Timeout) * time.Second)
	} else {
		client.SetTimeout(5 * time.Second)
	}
	// Resty's retry logs can include the authentication token in the URL.
	client.SetLogger(quietLogger{})
	client.SetBaseURL(apiConfig.APIHost)

	// Create Key for each requests
	nodeType_for_requests := func() string {
		if apiConfig.NodeType == "V2ray" && apiConfig.EnableVless {
			return "vless"
		} else {
			return apiConfig.NodeType
		}
	}()

	client.SetQueryParams(map[string]string{
		"node_id":   strconv.Itoa(apiConfig.NodeID),
		"node_type": strings.ToLower(nodeType_for_requests),
		"token":     apiConfig.Key,
	})
	// Read local rule list
	localRuleList := readLocalRuleList(apiConfig.RuleListPath)
	apiClient := &APIClient{
		client:        client,
		NodeID:        apiConfig.NodeID,
		Key:           apiConfig.Key,
		APIHost:       apiConfig.APIHost,
		NodeType:      apiConfig.NodeType,
		EnableVless:   apiConfig.EnableVless,
		VlessFlow:     apiConfig.VlessFlow,
		SpeedLimit:    apiConfig.SpeedLimit,
		DeviceLimit:   apiConfig.DeviceLimit,
		LocalRuleList: localRuleList,
		eTags:         make(map[string]string),
		AliveMap:      &AliveMap{},
	}
	return apiClient
}

// readLocalRuleList reads the local rule list file
func readLocalRuleList(path string) (LocalRuleList []api.DetectRule) {
	LocalRuleList = make([]api.DetectRule, 0)

	if path != "" {
		// open the file
		file, err := os.Open(path)
		// handle errors while opening
		if err != nil {
			log.Printf("Error when opening file: %s", err)
			return LocalRuleList
		}
		defer file.Close()
		fileScanner := bufio.NewScanner(file)

		// read line by line
		for fileScanner.Scan() {
			if strings.TrimSpace(fileScanner.Text()) == "" {
				continue
			}
			LocalRuleList = append(LocalRuleList, api.DetectRule{
				ID:      -1,
				Pattern: regexp.MustCompile(fileScanner.Text()),
			})
		}
		// handle first encountered error while reading
		if err := fileScanner.Err(); err != nil {
			log.Fatalf("Error while reading file: %s", err)
			return
		}
	}

	return LocalRuleList
}

// Describe return a description of the client
func (c *APIClient) Describe() api.ClientInfo {
	return api.ClientInfo{APIHost: c.APIHost, NodeID: c.NodeID, Key: c.Key, NodeType: c.NodeType}
}

// Debug set the client debug for client
func (c *APIClient) Debug() {
	c.client.SetDebug(true)
}

type quietLogger struct{}

func (quietLogger) Errorf(string, ...interface{}) {}
func (quietLogger) Warnf(string, ...interface{})  {}
func (quietLogger) Debugf(string, ...interface{}) {}

func transportError(err error) error {
	var e *url.Error
	if errors.As(err, &e) {
		return e.Err
	}
	return err
}

// A 304 is safe only after both the node and user updates were applied.
func (c *APIClient) InvalidateSnapshot() { clear(c.eTags) }

func (c *APIClient) parseResponse(res *resty.Response, path string, err error) (*simplejson.Json, error) {
	if err != nil {
		return nil, fmt.Errorf("request %s failed: %w", path, transportError(err))
	}

	if res.StatusCode() > 399 {
		return nil, fmt.Errorf("request %s failed (HTTP %d)", path, res.StatusCode())
	}

	rtn, err := simplejson.NewJson(res.Body())
	if err != nil {
		return nil, fmt.Errorf("invalid JSON from %s", path)
	}

	return rtn, nil
}

// GetNodeInfo will pull NodeInfo Config from panel
func (c *APIClient) GetNodeInfo() (nodeInfo *api.NodeInfo, err error) {
	server := new(serverConfig)
	path := "/api/v1/server/UniProxy/config"

	res, err := c.client.R().
		SetHeader("If-None-Match", c.eTags["node"]).
		ForceContentType("application/json").
		Get(path)

	// Etag identifier for a specific version of a resource. StatusCode = 304 means no changed
	if err == nil && res.StatusCode() == 304 {
		return nil, errors.New(api.NodeNotModified)
	}
	nodeInfoResp, err := c.parseResponse(res, path, err)
	if err != nil {
		return nil, err
	}
	if err := decodeNode(nodeInfoResp, server); err != nil {
		return nil, err
	}

	switch c.NodeType {
	case "V2ray", "Vmess", "Vless":
		nodeInfo, err = c.parseV2rayNodeResponse(server)
	case "Trojan":
		nodeInfo, err = c.parseTrojanNodeResponse(server)
	case "Shadowsocks":
		nodeInfo, err = c.parseSSNodeResponse(server)
	default:
		return nil, fmt.Errorf("unsupported node type: %s", c.NodeType)
	}

	if err != nil {
		return nil, fmt.Errorf("parse node info failed: %w", err)
	}

	// Compile once per accepted response. A 304 reuses the published list.
	if !c.DisableGetRule {
		rules, err := c.compileRules(server.Routes)
		if err != nil {
			if c.rules.Load() == nil {
				return nil, err
			}
			// Keep the last valid rules while other node/user updates continue.
			log.Warnf("Node %d: keeping previous rules: %v", c.NodeID, err)
		} else {
			c.rules.Store(&rules)
		}
	}
	c.eTags["node"] = res.Header().Get("Etag")
	return nodeInfo, nil
}

// GetUserList will pull user form panel
func (c *APIClient) GetUserList() (UserList *[]api.UserInfo, err error) {
	var payload struct{ Users []user }
	path := "/api/v1/server/UniProxy/user"

	switch c.NodeType {
	case "V2ray", "Trojan", "Shadowsocks", "Vmess", "Vless":
		break
	default:
		return nil, fmt.Errorf("unsupported node type: %s", c.NodeType)
	}

	res, err := c.client.R().
		SetHeader("If-None-Match", c.eTags["users"]).
		ForceContentType("application/json").
		Get(path)

	_, _ = c.GetUserAlive()

	// Etag identifier for a specific version of a resource. StatusCode = 304 means no changed
	if err == nil && res.StatusCode() == 304 {
		return nil, errors.New(api.UserNotModified)
	}
	if err != nil {
		return nil, fmt.Errorf("request %s failed: %w", path, transportError(err))
	}
	if res.StatusCode() != 200 {
		return nil, fmt.Errorf("request %s failed (HTTP %d)", path, res.StatusCode())
	}
	// Decode the whole snapshot once. Only an explicit empty array removes all users.
	if json.Unmarshal(res.Body(), &payload) != nil || payload.Users == nil {
		return nil, errors.New("invalid users list")
	}
	users := payload.Users

	var deviceLimit int = 0
	userList := make([]api.UserInfo, 0, len(users))
	for _, user := range users {
		if user.Id <= 0 || user.Uuid == "" || user.SpeedLimit < 0 {
			return nil, errors.New("invalid user entry")
		}
		u := api.UserInfo{
			UID:  user.Id,
			UUID: user.Uuid,
		}
		// Support 1.7.1 speed limit
		if c.SpeedLimit > 0 {
			u.SpeedLimit = uint64(c.SpeedLimit * 1000000 / 8)
		} else {
			u.SpeedLimit = uint64(user.SpeedLimit * 1000000 / 8)
		}
		//Prefer local config
		if c.DeviceLimit > 0 {
			deviceLimit = c.DeviceLimit
		} else {
			deviceLimit = user.DeviceLimit
		}

		u.DeviceLimit = deviceLimit
		u.Email = u.UUID + "@v2board.user"
		if c.NodeType == "Shadowsocks" {
			u.Passwd = u.UUID
		}

		userList = append(userList, u)
	}

	c.eTags["users"] = res.Header().Get("Etag")
	return &userList, nil
}

// GetUserAlive will fetch the alive_ip count for users
func (c *APIClient) GetUserAlive() (map[int]int, error) {
	const path = "/api/v1/server/UniProxy/alivelist"
	r, err := c.client.R().
		ForceContentType("application/json").
		Get(path)
	if err != nil {
		return nil, transportError(err)
	}
	var snapshot AliveMap
	if r.StatusCode() != 200 || json.Unmarshal(r.Body(), &snapshot) != nil || snapshot.Alive == nil {
		return nil, errors.New("invalid alive list")
	}
	c.AliveMap = &snapshot
	return snapshot.Alive, nil
}

func (c *APIClient) compileRules(routes []route) ([]api.DetectRule, error) {
	rules := make([]api.DetectRule, len(c.LocalRuleList), len(c.LocalRuleList)+len(routes))
	copy(rules, c.LocalRuleList)
	for i, route := range routes {
		if route.Action != "block" {
			continue
		}
		if len(route.Match) == 0 {
			continue
		}
		for _, pattern := range route.Match {
			if strings.TrimSpace(pattern) == "" {
				return nil, fmt.Errorf("empty pattern in block rule %d", route.Id)
			}
		}
		pattern, err := regexp.Compile(strings.Join(route.Match, "|"))
		if err != nil {
			return nil, fmt.Errorf("invalid block rule %d: %w", i, err)
		}
		// Use the real database ID, never the position in the response.
		rules = append(rules, api.DetectRule{ID: route.Id, Pattern: pattern})
	}
	return rules, nil
}

// GetNodeRule returns the immutable local and panel rules for this node.
func (c *APIClient) GetNodeRule() (*[]api.DetectRule, error) {
	rules := c.rules.Load()
	if rules == nil {
		return nil, errors.New("node rules not loaded")
	}
	return rules, nil
}

// ReportNodeStatus implements the API interface
func (c *APIClient) ReportNodeStatus(nodeStatus *api.NodeStatus) (err error) {
	return nil
}

// ReportNodeOnlineUsers implements the API interface
func (c *APIClient) ReportNodeOnlineUsers(onlineUserList *[]api.OnlineUser) error {
	data := make(map[int][]string)
	for _, onlineuser := range *onlineUserList {
		// json structure: { UID1:["ip1","ip2"],UID2:["ip3","ip4"] }
		data[onlineuser.UID] = append(data[onlineuser.UID], onlineuser.IP)
	}

	return c.postReport("alive", rand.Text(), data)
}

// parseTrojanNodeResponse parse the response for the given nodeInfo format
func (c *APIClient) parseTrojanNodeResponse(s *serverConfig) (*api.NodeInfo, error) {
	var (
		host   string
		header json.RawMessage
	)
	transportProtocol := func() string {
		if s.Network == "" {
			return "tcp"
		} else {
			return s.Network
		}
	}()
	switch transportProtocol {
	case "ws":
		if s.NetworkSettings.Headers != nil {
			if httpHeader, err := s.NetworkSettings.Headers.MarshalJSON(); err != nil {
				return nil, err
			} else {
				b, _ := simplejson.NewJson(httpHeader)
				host = b.Get("Host").MustString()
			}
		}
	case "tcp":
		if s.NetworkSettings.Header != nil {
			if httpHeader, err := s.NetworkSettings.Header.MarshalJSON(); err != nil {
				return nil, err
			} else {
				header = httpHeader
			}
		}
	}
	// Create GeneralNodeInfo
	nodeInfo := &api.NodeInfo{
		NodeType:          c.NodeType,
		NodeID:            c.NodeID,
		Port:              uint32(s.ServerPort),
		TransportProtocol: transportProtocol,
		Path:              s.NetworkSettings.Path,
		EnableTLS:         true,
		Host:              host,
		Header:            header,
		ServiceName:       s.NetworkSettings.ServiceName,
		NameServerConfig:  s.parseDNSConfig(),
	}
	return nodeInfo, nil
}

// parseSSNodeResponse parse the response for the given nodeInfo format
func (c *APIClient) parseSSNodeResponse(s *serverConfig) (*api.NodeInfo, error) {
	var header json.RawMessage

	if s.Obfs == "http" {
		path := "/"
		if p := s.ObfsSettings.Path; p != "" {
			if strings.HasPrefix(p, "/") {
				path = p
			} else {
				path += p
			}
		}
		h := simplejson.New()
		h.Set("type", "http")
		h.SetPath([]string{"request", "path"}, path)
		header, _ = h.Encode()
	}
	// Create GeneralNodeInfo
	return &api.NodeInfo{
		NodeType:          c.NodeType,
		NodeID:            c.NodeID,
		Port:              uint32(s.ServerPort),
		TransportProtocol: "tcp",
		CypherMethod:      s.Cipher,
		ServerKey:         s.ServerKey, // shadowsocks2022 share key
		NameServerConfig:  s.parseDNSConfig(),
		Header:            header,
	}, nil
}

// parseV2rayNodeResponse parse the response for the given nodeInfo format
func (c *APIClient) parseV2rayNodeResponse(s *serverConfig) (*api.NodeInfo, error) {
	var (
		host          string
		header        json.RawMessage
		enableTLS     bool
		enableREALITY bool
		dest          string
		xver          uint64
	)
	if s.Tls == 2 && !c.LocalREALITYTarget {
		var err error
		t := s.TlsSettings
		dest, xver, err = realityTarget(t.Dest, t.Sni, t.ServerPort, t.Xver)
		if err != nil {
			return nil, err
		}
	}
	realityconfig := api.REALITYConfig{
		Dest:             dest,
		ProxyProtocolVer: xver,
		ServerNames:      []string{s.TlsSettings.Sni},
		PrivateKey:       s.TlsSettings.PrivateKey,
		ShortIds:         []string{s.TlsSettings.ShortId},
	}
	switch s.Network {
	case "ws":
		if s.NetworkSettings.Headers != nil {
			if httpHeader, err := s.NetworkSettings.Headers.MarshalJSON(); err != nil {
				return nil, err
			} else {
				b, _ := simplejson.NewJson(httpHeader)
				host = b.Get("Host").MustString()
			}
		}
	case "tcp":
		if s.NetworkSettings.Header != nil {
			if httpHeader, err := s.NetworkSettings.Header.MarshalJSON(); err != nil {
				return nil, err
			} else {
				header = httpHeader
			}
		}
	case "httpupgrade", "xhttp":
		if s.NetworkSettings.Headers != nil {
			if httpHeaders, err := s.NetworkSettings.Headers.MarshalJSON(); err != nil {
				return nil, err
			} else {
				b, _ := simplejson.NewJson(httpHeaders)
				host = b.Get("Host").MustString()
			}
		}
		if s.NetworkSettings.Host != "" {
			host = s.NetworkSettings.Host
		}
	}

	if s.Tls != 0 {
		enableTLS = true
		if s.Tls == 2 {
			enableREALITY = true
		}
	}

	// Create GeneralNodeInfo
	return &api.NodeInfo{
		NodeType:          c.NodeType,
		NodeID:            c.NodeID,
		Port:              uint32(s.ServerPort),
		AlterID:           0,
		TransportProtocol: s.Network,
		EnableTLS:         enableTLS,
		Path:              s.NetworkSettings.Path,
		Host:              host,
		EnableVless:       c.EnableVless,
		VlessFlow:         s.VlessFlow,
		ServiceName:       s.NetworkSettings.ServiceName,
		Header:            header,
		EnableREALITY:     enableREALITY,
		REALITYConfig:     &realityconfig,
		NameServerConfig:  s.parseDNSConfig(),
	}, nil
}

func (s *serverConfig) parseDNSConfig() (nameServerList []*conf.NameServerConfig) {
	for i := range s.Routes {
		if s.Routes[i].Action == "dns" {
			nameServerList = append(nameServerList, &conf.NameServerConfig{
				Address: &conf.Address{Address: net.ParseAddress(s.Routes[i].ActionValue)},
				Domains: s.Routes[i].Match,
			})
		}
	}

	return
}
