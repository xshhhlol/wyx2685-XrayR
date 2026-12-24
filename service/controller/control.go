package controller

import (
	"context"
	"fmt"

	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/features/stats"
	"github.com/xtls/xray-core/proxy"

	"github.com/wyx2685/XrayR/api"
	"github.com/wyx2685/XrayR/api/newV2board"
	"github.com/wyx2685/XrayR/common/limiter"
)

func addUsers(handler inbound.Handler, users []*protocol.MemoryUser) error {
	tag := handler.Tag()
	inboundInstance, ok := handler.(proxy.GetInbound)
	if !ok {
		return fmt.Errorf("handler %s has not implemented proxy.GetInbound", tag)
	}

	userManager, ok := inboundInstance.GetInbound().(proxy.UserManager)
	if !ok {
		return fmt.Errorf("handler %s has not implemented proxy.UserManager", tag)
	}
	for _, mUser := range users {
		err := userManager.AddUser(context.Background(), mUser)
		if err != nil {
			// A previous refresh may have applied a prefix before failing.
			if found := userManager.GetUser(context.Background(), mUser.Email); found != nil && found.Account.Equals(mUser.Account) {
				continue
			}
			return err
		}
	}
	return nil
}

func (c *Controller) removeUsers(users []string, tag string) error {
	handler, err := c.ibm.GetHandler(context.Background(), tag)
	if err != nil {
		return fmt.Errorf("no such inbound tag: %s", err)
	}
	inboundInstance, ok := handler.(proxy.GetInbound)
	if !ok {
		return fmt.Errorf("handler %s is not implement proxy.GetInbound", tag)
	}

	userManager, ok := inboundInstance.GetInbound().(proxy.UserManager)
	if !ok {
		return fmt.Errorf("handler %s does not implement proxy.UserManager", tag)
	}
	for _, email := range users {
		if userManager.GetUser(context.Background(), email) == nil {
			continue
		}
		err = userManager.RemoveUser(context.Background(), email)
		if err != nil {
			return err
		}
	}
	return nil
}

type trafficSample struct {
	counter stats.Counter
	bytes   int64
}

// The periodic reporter is the only consumer of these counters. Keep them
// readable during the request and subtract only the samples acknowledged by
// the panel. Concurrent writes then remain available to the next report.
func (c *Controller) reportTraffic(traffic []api.UserTraffic, samples []trafficSample) error {
	if len(traffic) == 0 {
		return nil
	}
	if !c.config.DisableUploadTraffic {
		if client, ok := c.apiClient.(*newV2board.APIClient); ok {
			if c.pending != nil {
				return fmt.Errorf("previous traffic report not confirmed")
			}
			c.newTrafficBatch(traffic, samples)
			return c.sendPending(client)
		}
		if err := c.apiClient.ReportUserTraffic(&traffic); err != nil {
			return err
		}
	}
	// When uploading is disabled we still rotate the local speed-limit window.
	acknowledge(samples)
	return nil
}

func (c *Controller) AddInboundLimiter(tag string, nodeSpeedLimit uint64, userList *[]api.UserInfo, globalDeviceLimitConfig *limiter.GlobalDeviceLimitConfig) error {
	allow := c.config.EnableSplice && (c.config.AutoSpeedLimitConfig == nil || c.config.AutoSpeedLimitConfig.Limit <= 0)
	return c.dispatcher.Limiter.AddInboundWithSplice(tag, nodeSpeedLimit, userList, globalDeviceLimitConfig, allow)
}

func (c *Controller) UpdateInboundLimiter(tag string, updatedUserList *[]api.UserInfo) error {
	err := c.dispatcher.Limiter.UpdateInboundLimiter(tag, updatedUserList)
	return err
}

func (c *Controller) DeleteInboundLimiter(tag string) error {
	err := c.dispatcher.Limiter.DeleteInboundLimiter(tag)
	return err
}

func (c *Controller) GetOnlineDevice(tag string) (*[]api.OnlineUser, error) {
	return c.dispatcher.Limiter.GetOnlineDevice(tag)
}

func (c *Controller) UpdateRule(tag string, newRuleList []api.DetectRule) error {
	err := c.dispatcher.RuleManager.UpdateRule(tag, newRuleList)
	return err
}

func (c *Controller) GetDetectResult(tag string) (*[]api.DetectResult, error) {
	return c.dispatcher.RuleManager.GetDetectResult(tag)
}
