package controller

import (
	"context"
	"fmt"
	"sync"

	"github.com/wyx2685/XrayR/api"
	"github.com/wyx2685/XrayR/api/newV2board"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/features/outbound"
)

// Controllers share the core's tag namespace. Keep the ownership check,
// registration and rollback together. No panel I/O is done under this lock.
var bindingMu sync.Mutex

type bindingConfig struct {
	port uint32
	in   *core.InboundHandlerConfig
	out  *core.OutboundHandlerConfig
}
type binding struct {
	in  inbound.Handler
	out outbound.Handler
}

func (c *Controller) planBindings(node *api.NodeInfo) ([]bindingConfig, error) {
	tag := fmt.Sprintf("%s_%s_%d", node.NodeType, c.config.ListenIP, node.Port)
	var plan []bindingConfig
	add := func(n *api.NodeInfo, tag string) error {
		if n.Port == 0 || n.Port > 65535 {
			return fmt.Errorf("invalid port for %s", tag)
		}
		in, err := InboundBuilder(c.config, n, tag)
		if err != nil {
			return err
		}
		out, err := OutboundBuilder(c.config, n, tag)
		if err != nil {
			return err
		}
		plan = append(plan, bindingConfig{n.Port, in, out})
		return nil
	}
	if node.NodeType != "Shadowsocks-Plugin" {
		if err := add(node, tag); err != nil {
			return nil, err
		}
	} else {
		// Keep the local Shadowsocks listener and its transport as a single unit.
		local, front := *node, *node
		local.TransportProtocol, local.EnableTLS = "tcp", false
		front.Port++
		front.NodeType = "dokodemo-door"
		if err := add(&local, tag); err != nil {
			return nil, err
		}
		if err := add(&front, "dokodemo-door_"+tag+"+1"); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

// Create the actual core objects and register the candidate users off-line.
// Bad transports or credentials must fail before we disturb a working port.
func (c *Controller) prepare(plan []bindingConfig, node *api.NodeInfo, users *[]api.UserInfo) ([]binding, error) {
	handlers := make([]binding, len(plan))
	for i, p := range plan {
		raw, err := core.CreateObject(c.server, p.in)
		if err != nil {
			c.releaseBindings(handlers)
			return nil, err
		}
		handlers[i].in = raw.(inbound.Handler)
		raw, err = core.CreateObject(c.server, p.out)
		if err != nil {
			c.releaseBindings(handlers)
			return nil, err
		}
		handlers[i].out = raw.(outbound.Handler)
	}
	builder := Controller{Tag: plan[0].in.Tag, nodeInfo: node, config: c.config, panelType: c.panelType}
	accounts, err := builder.prepareUsers(users)
	if err == nil {
		err = addUsers(handlers[0].in, accounts)
	}
	if err != nil {
		c.releaseBindings(handlers)
		return nil, err
	}
	return handlers, nil
}

func (c *Controller) releaseBindings(handlers []binding) {
	ctx := context.Background()
	for i := len(handlers) - 1; i >= 0; i-- {
		h := handlers[i]
		if h.in != nil {
			// AddHandler can register before Start fails. Never remove a different
			// controller's handler when the tag was already in use.
			if current, _ := c.ibm.GetHandler(ctx, h.in.Tag()); current == h.in {
				_ = c.ibm.RemoveHandler(ctx, h.in.Tag())
			} else {
				_ = h.in.Close()
			}
		}
		if h.out != nil {
			if c.obm.GetHandler(h.out.Tag()) == h.out {
				_ = c.obm.RemoveHandler(ctx, h.out.Tag())
			}
			// The pinned outbound manager only forgets the tag.
			_ = h.out.Close()
		}
	}
}

func (c *Controller) install(handlers []binding) error {
	ctx := context.Background()
	for _, h := range handlers {
		if err := c.obm.AddHandler(ctx, h.out); err != nil {
			c.releaseBindings(handlers)
			return err
		}
		if err := c.ibm.AddHandler(ctx, h.in); err != nil {
			c.releaseBindings(handlers)
			return err
		}
	}
	return nil
}

// Check for tag conflicts before closing an existing listener or holding
// a limiter that may belong to another node.
func (c *Controller) checkOwnership(plan []bindingConfig) error {
	for _, p := range plan {
		tag := p.in.Tag
		in, _ := c.ibm.GetHandler(context.Background(), tag)
		out := c.obm.GetHandler(tag)
		for _, h := range c.active {
			if in == h.in {
				in = nil
			}
			if out == h.out {
				out = nil
			}
		}
		if in != nil || out != nil {
			return fmt.Errorf("tag %s is already in use", tag)
		}
	}
	return nil
}

func (c *Controller) healthy() bool {
	if len(c.active) != len(c.plan) {
		return false
	}
	for _, h := range c.active {
		current, err := c.ibm.GetHandler(context.Background(), h.in.Tag())
		if err != nil || current != h.in || c.obm.GetHandler(h.out.Tag()) != h.out {
			return false
		}
		if listener, ok := current.(interface{ Listening() bool }); ok && !listener.Listening() {
			return false
		}
	}
	return true
}

// The last successful plan contains the built settings, including certificates.
// Rebuild users from the latest accepted list, not the list at the last rebind.
func (c *Controller) restore() error {
	if err := c.checkOwnership(c.plan); err != nil {
		return err
	}
	handlers, err := c.prepare(c.plan, c.nodeInfo, c.userList)
	if err != nil {
		return err
	}
	c.releaseBindings(c.active)
	c.active = nil
	if err := c.install(handlers); err != nil {
		return err
	}
	c.active = handlers
	return nil
}

func (c *Controller) repairListeners() error {
	if c.healthy() {
		return nil
	}
	bindingMu.Lock()
	defer bindingMu.Unlock()
	if err := c.restore(); err != nil {
		return err
	}
	c.logger.Warn("Restored missing listener from last working configuration")
	return nil
}

func overlaps(old, next []bindingConfig) bool {
	for _, a := range old {
		for _, b := range next {
			if a.port == b.port || a.in.Tag == b.in.Tag {
				return true
			}
		}
	}
	return false
}

func (c *Controller) replaceBindings(node *api.NodeInfo, users *[]api.UserInfo, rules *[]api.DetectRule) error {
	plan, err := c.planBindings(node)
	if err != nil {
		return err
	}
	handlers, err := c.prepare(plan, node, users)
	if err != nil {
		return err
	}
	bindingMu.Lock()
	defer bindingMu.Unlock()
	if err := c.checkOwnership(plan); err != nil {
		c.releaseBindings(handlers)
		return err
	}
	tag := plan[0].in.Tag
	// Don't expose the candidate before its limiter and audit rules are ready.
	resume := c.dispatcher.Limiter.Hold(tag)
	defer resume()
	shared := overlaps(c.plan, plan)
	if shared {
		c.releaseBindings(c.active)
		c.active = nil
	}
	if err := c.install(handlers); err != nil {
		if shared {
			if rollback := c.restore(); rollback != nil {
				return fmt.Errorf("apply failed: %w; restore failed: %v", err, rollback)
			}
		}
		return err
	}
	// On a port move the previous listener stays live until the new bind succeeds.
	if c.nodeInfo != nil {
		if !shared {
			c.releaseBindings(c.active)
		}
		c.retire(c.Tag, *c.userList)
		if rules == nil && c.Tag != tag {
			if previous, ok := c.dispatcher.RuleManager.InboundRule.Load(c.Tag); ok {
				list := previous.([]api.DetectRule)
				rules = &list
			}
		}
		if c.Tag != tag {
			c.dispatcher.RuleManager.Remove(c.Tag)
		}
		_ = c.DeleteInboundLimiter(c.Tag)
	}
	c.plan, c.active = plan, handlers
	c.Tag, c.nodeInfo, c.userList = tag, node, users
	if _, ok := c.apiClient.(*newV2board.APIClient); ok {
		c.dispatcher.RuleManager.Attach(tag, &c.audit)
	}
	if rules != nil {
		_ = c.UpdateRule(tag, *rules)
	}
	if err := c.AddInboundLimiter(tag, node.SpeedLimit, users, c.config.GlobalDeviceLimitConfig); err != nil {
		return err
	}
	c.syncAliveList()
	return nil
}
