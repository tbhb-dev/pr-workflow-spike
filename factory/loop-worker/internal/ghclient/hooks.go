// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// HookDelivery is one entry of the App's webhook delivery list.
type HookDelivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	Redelivery  bool      `json:"redelivery"`
	Status      string    `json:"status"`
	StatusCode  int       `json:"status_code"`
	Event       string    `json:"event"`
	Action      string    `json:"action"`
}

// Failed reports a delivery the receiver did not answer with a 2xx.
func (d HookDelivery) Failed() bool { return d.StatusCode < 200 || d.StatusCode > 299 }

// appCall sends one request authenticated with the App's own JWT (not an installation token).
func (c *Client) appCall(ctx context.Context, method, path string) (int, []byte, error) {
	a, ok := c.auth.(*AppAuth)
	if !ok {
		return 0, nil, errors.New("ghclient: App JWT calls need App auth")
	}
	if err := c.reserve(); err != nil {
		return 0, nil, err
	}
	a.mu.Lock()
	if a.key == nil {
		k, err := a.loadKey()
		if err != nil {
			a.mu.Unlock()
			return 0, nil, err
		}
		a.key = k
	}
	jwt, err := signJWT(a.key, c.opt.AppID, c.now())
	a.mu.Unlock()
	if err != nil {
		return 0, nil, errors.New("ghclient: cannot sign app JWT")
	}
	ctx, cancel := context.WithTimeout(ctx, c.opt.Timeout)
	defer cancel()
	status, _, body, err := c.exchange(ctx, method, c.base.Scheme+"://"+c.base.Host+path, jwt, nil)
	return status, body, err
}

// ListHookDeliveries is GET /app/hook/deliveries: the App's most recent deliveries, newest first.
func (c *Client) ListHookDeliveries(ctx context.Context) ([]HookDelivery, error) {
	status, body, err := c.appCall(ctx, "GET", "/app/hook/deliveries?per_page=100")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &GitHubError{status, "list hook deliveries: " + message(body)}
	}
	var out []HookDelivery
	if json.Unmarshal(body, &out) != nil {
		return nil, errors.New("ghclient: bad hook deliveries response")
	}
	return out, nil
}

// RedeliverHook is POST /app/hook/deliveries/{id}/attempts.
func (c *Client) RedeliverHook(ctx context.Context, id int64) error {
	status, body, err := c.appCall(ctx, "POST", "/app/hook/deliveries/"+strconv.FormatInt(id, 10)+"/attempts")
	if err != nil {
		return err
	}
	if status != http.StatusAccepted && status != http.StatusOK {
		return &GitHubError{status, "redeliver: " + message(body)}
	}
	return nil
}
