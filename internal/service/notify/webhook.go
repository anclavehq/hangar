package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
)

const (
	deliveryTimeout     = 10 * time.Second
	idleConnTimeout     = 90 * time.Second
	maxDrainedBodyBytes = 64 << 10
)

type webhookTarget struct {
	id        string
	endpoint  string
	authToken string
	region    string
	client    *http.Client
}

func newHTTPClient(concurrency int) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = concurrency
	transport.IdleConnTimeout = idleConnTimeout
	return &http.Client{Transport: transport}
}

func (t *webhookTarget) Deliver(ctx context.Context, rec events.Record) error {
	cfg, err := bucket.GetNotification(rec.Bucket)
	if err != nil {
		return fmt.Errorf("load notification rules of %s: %w", rec.Bucket, err)
	}

	rules := matchingRules(cfg, t.id, rec)
	if len(rules) == 0 {
		return events.ErrSkip
	}

	for _, rule := range rules {
		if err := t.post(ctx, newEventMessage(rec, rule.ID, t.region)); err != nil {
			return err
		}
	}
	return nil
}

func (t *webhookTarget) post(ctx context.Context, msg eventMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode event for webhook %s: %w", t.id, err)
	}

	ctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request for webhook %s: %w", t.id, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if t.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+t.authToken)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("post event to webhook %s: %w", t.id, err)
	}
	defer resp.Body.Close()

	// Draining only lets the transport reuse the connection; a failed drain costs a new connection, never the event.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainedBodyBytes))

	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return nil
	}

	err = fmt.Errorf("webhook %s answered %s", t.id, resp.Status)
	if permanentRejection(resp.StatusCode) {
		return fmt.Errorf("%w: %w", events.ErrDrop, err)
	}
	return err
}

func permanentRejection(status int) bool {
	if status < http.StatusBadRequest || status >= http.StatusInternalServerError {
		return false
	}

	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden:
		return false
	}
	return true
}
