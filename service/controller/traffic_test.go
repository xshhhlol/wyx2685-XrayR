package controller

import (
	"context"
	"errors"
	"testing"

	"github.com/wyx2685/XrayR/api"
	corestats "github.com/xtls/xray-core/app/stats"
)

type trafficPanel struct {
	api.API
	report func([]api.UserTraffic) error
}

func (p trafficPanel) ReportUserTraffic(records *[]api.UserTraffic) error {
	return p.report(*records)
}

func TestTrafficAcknowledgement(t *testing.T) {
	m, err := corestats.NewManager(context.Background(), &corestats.Config{})
	if err != nil {
		t.Fatal(err)
	}
	users := []api.UserInfo{{UID: 7, Email: "test"}, {UID: 8, Email: "idle"}}
	c := Controller{Tag: "local", stm: m, userList: &users, config: &Config{AutoSpeedLimitConfig: &AutoSpeedLimitConfig{}}}
	prefix := "user>>>local|test|7>>>traffic>>>"
	up, _ := m.RegisterCounter(prefix + "uplink")
	down, _ := m.RegisterCounter(prefix + "downlink")
	up.Add(12)
	down.Add(23)
	rejected := errors.New("report failed")
	calls := 0
	c.apiClient = trafficPanel{report: func(rows []api.UserTraffic) error {
		calls++
		// These bytes arrive after the payload was composed.
		up.Add(3)
		down.Add(9)
		if calls == 1 {
			return rejected
		}
		return nil
	}}
	check := func(wantUp, wantDown int64, wantErr error) {
		t.Helper()
		tag, rows, samples := c.collectTraffic()
		if tag != "local" || len(rows) != 1 || rows[0].UID != 7 || rows[0].Upload != wantUp || rows[0].Download != wantDown {
			t.Fatalf("unexpected report: %s %+v", tag, rows)
		}
		if err := c.reportTraffic(rows, samples); err != wantErr {
			t.Fatalf("report: %v", err)
		}
	}
	check(12, 23, rejected)
	check(15, 32, nil)
	check(3, 9, nil)
	c.config.DisableUploadTraffic = true
	check(3, 9, nil)
	if up.Value() != 0 || down.Value() != 0 || calls != 3 {
		t.Fatalf("local reset: up=%d down=%d reports=%d", up.Value(), down.Value(), calls)
	}
	down.Add(8)
	c.config.DisableUploadTraffic = false
	check(0, 8, nil)
	if up.Value() != 3 || down.Value() != 9 {
		t.Fatal("lost bytes during one-way report")
	}
}
