// Copyright (C) 2025 Dashi Project
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// WebhookPayload is the JSON body sent to a callback URL when a sponsorship completes or fails.
type WebhookPayload struct {
	SponsorshipID string `json:"sponsorshipId"`
	Status        string `json:"status"`
	Digest        string `json:"digest,omitempty"`
	Network       string `json:"network"`
	Timestamp     string `json:"timestamp"`
}

var webhookClient = &http.Client{Timeout: 10 * time.Second}

// sendWebhook posts the payload to callbackURL. Errors are logged and swallowed —
// webhook delivery is best-effort and never affects the sponsorship outcome.
func sendWebhook(callbackURL string, payload WebhookPayload) {
	body, err := json.Marshal(payload)
	if err != nil {
		slog.Error("webhook marshal failed", "url", callbackURL, "err", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, callbackURL, bytes.NewReader(body))
	if err != nil {
		slog.Error("webhook request failed", "url", callbackURL, "err", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Dashi/"+version)

	resp, err := webhookClient.Do(req)
	if err != nil {
		slog.Error("webhook delivery failed", "url", callbackURL, "err", err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		slog.Info("webhook delivered", "url", callbackURL, "http_status", resp.StatusCode)
	} else {
		slog.Warn("webhook rejected by receiver", "url", callbackURL, "http_status", resp.StatusCode)
	}
}
