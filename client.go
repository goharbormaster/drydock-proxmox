package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// ProxmoxClient is a Proxmox VE (PVE API) drydock. Authentication is
// either API-token (preferred: tokenId + tokenSecret) or classic
// ticket auth (username/password, ticket cached per process).
type ProxmoxClient struct {
	baseURL     string
	tokenID     string
	tokenSecret string
	username    string
	password    string

	mu     sync.Mutex
	ticket string
	csrf   string

	httpClient       *http.Client
	additional       map[string]string
	operationTimeout time.Duration
	ipLookupTimeout  time.Duration
	ipPollInterval   time.Duration
}

func (c *ProxmoxClient) Init(config model.PluginConfig) error {
	baseURL := strings.TrimSpace(config.Conn["baseURL"])
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	parsed, err := url.ParseRequestURI(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("invalid 'baseURL' %q: must be a valid http or https URL", baseURL)
	}
	c.baseURL = strings.TrimRight(baseURL, "/")
	c.tokenID = strings.TrimSpace(config.Conn["tokenId"])
	c.tokenSecret = config.Conn["tokenSecret"]
	c.username = strings.TrimSpace(config.Conn["username"])
	c.password = config.Conn["password"]
	if c.tokenID == "" && c.username == "" {
		return fmt.Errorf("missing authentication: set tokenId/tokenSecret or username/password")
	}
	c.additional = config.Additional
	c.operationTimeout = secondsSetting(config.Settings, "operationTimeoutSeconds", defaultOperationTimeout)
	c.ipLookupTimeout = secondsSetting(config.Settings, "ipLookupTimeoutSeconds", defaultIPLookupTimeout)
	c.ipPollInterval = secondsSetting(config.Settings, "ipPollIntervalSeconds", defaultIPPollInterval)
	c.httpClient = &http.Client{Timeout: c.operationTimeout}
	return nil
}

// secondsSetting parses an integer-seconds plugin setting, falling
// back (with a warning) when unset, non-numeric, or non-positive.
func secondsSetting(settings map[string]string, key string, fallback time.Duration) time.Duration {
	raw, ok := settings[key]
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	secs, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || secs <= 0 {
		slog.Warn("ignoring invalid plugin setting value, using default",
			"key", key, "value", raw, "default", fallback.String())
		return fallback
	}
	return time.Duration(secs) * time.Second
}

func (c *ProxmoxClient) opTimeout() time.Duration {
	if c.operationTimeout > 0 {
		return c.operationTimeout
	}
	return defaultOperationTimeout
}

func (c *ProxmoxClient) ipTimeout() time.Duration {
	if c.ipLookupTimeout > 0 {
		return c.ipLookupTimeout
	}
	return defaultIPLookupTimeout
}

func (c *ProxmoxClient) pollInterval() time.Duration {
	if c.ipPollInterval > 0 {
		return c.ipPollInterval
	}
	return defaultIPPollInterval
}

func (c *ProxmoxClient) useTokenAuth() bool { return c.tokenID != "" && c.tokenSecret != "" }

// ensureTicket obtains (or reuses) a PVE ticket for ticket auth.
func (c *ProxmoxClient) ensureTicket(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ticket != "" {
		return nil
	}
	form := url.Values{}
	form.Set("username", c.username)
	form.Set("password", c.password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/access/ticket", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request access ticket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("access ticket: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var envelope struct {
		Data struct {
			Ticket              string `json:"ticket"`
			CSRFPreventionToken string `json:"CSRFPreventionToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("decode access ticket: %w", err)
	}
	c.ticket = envelope.Data.Ticket
	c.csrf = envelope.Data.CSRFPreventionToken
	return nil
}

// do performs one PVE API call with a form-encoded body (nil form =
// no body) and decodes the envelope's data field into out.
func (c *ProxmoxClient) do(ctx context.Context, method, path string, form url.Values, out any) error {
	err := c.doOnce(ctx, method, path, form, out)
	if err == nil {
		return nil
	}
	// Ticket auth: refresh an expired ticket once on 401.
	if !c.useTokenAuth() && strings.Contains(err.Error(), "HTTP 401") {
		c.mu.Lock()
		c.ticket, c.csrf = "", ""
		c.mu.Unlock()
		if terr := c.ensureTicket(ctx); terr == nil {
			return c.doOnce(ctx, method, path, form, out)
		}
	}
	return err
}

func (c *ProxmoxClient) doOnce(ctx context.Context, method, path string, form url.Values, out any) error {
	var reader io.Reader
	if form != nil {
		reader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if c.useTokenAuth() {
		req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s=%s", c.tokenID, c.tokenSecret))
	} else {
		if err := c.ensureTicket(ctx); err != nil {
			return err
		}
		c.mu.Lock()
		ticket, csrf := c.ticket, c.csrf
		c.mu.Unlock()
		req.Header.Set("Cookie", "PVEAuthCookie="+ticket)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("CSRFPreventionToken", csrf)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil && len(body) > 0 {
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			return fmt.Errorf("decode %s %s response: %w", method, path, err)
		}
		if len(envelope.Data) > 0 && string(envelope.Data) != "null" {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				return fmt.Errorf("decode %s %s data: %w", method, path, err)
			}
		}
	}
	return nil
}

// waitTask polls a PVE task UPID until it stops.
func (c *ProxmoxClient) waitTask(ctx context.Context, node string, upid string) error {
	if upid == "" {
		return nil
	}
	path := fmt.Sprintf("/nodes/%s/tasks/%s/status", url.PathEscape(node), url.PathEscape(upid))
	for {
		var st struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, &st); err != nil {
			return fmt.Errorf("poll task %s: %w", upid, err)
		}
		if st.Status == "stopped" {
			if st.ExitStatus != "" && !strings.HasPrefix(st.ExitStatus, "OK") {
				return fmt.Errorf("task %s failed: %s", upid, st.ExitStatus)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
