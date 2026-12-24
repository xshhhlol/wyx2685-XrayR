package newV2board

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/wyx2685/XrayR/api"
)

const VisitBatchSize = 2000

// Keep the original request bodies for older panels. The same id must be
// used for retries of the exact same payload, never for newer traffic.
func (c *APIClient) postReport(action, id string, payload any) error {
	path := "/api/v1/server/UniProxy/" + action
	r, err := c.client.R().SetHeader("X-Report-ID", id).SetBody(payload).Post(path)
	if err != nil {
		return fmt.Errorf("panel %s transport failure: %w", action, transportError(err))
	}
	var ack struct {
		Data bool `json:"data"`
	}
	if r.StatusCode() != http.StatusOK || json.Unmarshal(r.Body(), &ack) != nil || !ack.Data {
		return fmt.Errorf("panel %s did not confirm batch (HTTP %d)", action, r.StatusCode())
	}
	return nil
}

func (c *APIClient) ReportUserTraffic(rows *[]api.UserTraffic) error {
	return c.ReportTrafficBatch(rand.Text(), *rows)
}

func (c *APIClient) ReportTrafficBatch(id string, rows []api.UserTraffic) error {
	if len(rows) == 0 {
		return nil
	}
	data := make(map[int][2]int64, len(rows))
	for _, r := range rows {
		amounts := data[r.UID]
		amounts[0] += r.Upload
		amounts[1] += r.Download
		data[r.UID] = amounts
	}
	return c.postReport("push", id, data)
}

type rejection struct {
	UID    int    `json:"uid"`
	Route  int    `json:"block_route_id,omitempty"`
	Dest   string `json:"dest"`
	Hit    string `json:"hit"`
	Source string `json:"src_ip,omitempty"`
	Time   int64  `json:"time"`
	Status string `json:"status"`
}

func (c *APIClient) ReportVisitBatch(id string, events []api.DetectResult) error {
	if len(events) == 0 {
		return nil
	}
	if len(events) > VisitBatchSize {
		return fmt.Errorf("visit batch too large: %d", len(events))
	}
	rows := make([]rejection, len(events))
	for i, e := range events {
		if e.UID <= 0 || e.Destination == "" || e.Time <= 0 {
			return fmt.Errorf("incomplete audit event %d", i)
		}
		rows[i] = rejection{UID: e.UID, Dest: e.Destination, Source: e.Source, Hit: e.Hit, Time: e.Time, Status: "rejected"}
		if e.RuleID > 0 {
			rows[i].Route = e.RuleID
		}
	}
	return c.postReport("visit", id, rows)
}

func (c *APIClient) ReportIllegal(events *[]api.DetectResult) error {
	for left := *events; len(left) > 0; {
		n := min(len(left), VisitBatchSize)
		if err := c.ReportVisitBatch(rand.Text(), left[:n]); err != nil {
			return err
		}
		left = left[n:]
	}
	return nil
}
