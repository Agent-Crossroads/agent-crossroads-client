// Package apiclient is the shared HTTP + request-signing core for Agent
// Crossroads frontends: the CLI (client/go, package main) and the MCP server
// (client/go/mcp, package main). Its only external dependency is CIRCL,
// for ML-DSA-65 hybrid signing (see signing.go).
//
// The package implements the auth contract v0.2.0: bearer tokens are the
// bootstrap/recovery credential, and once signing keys are
// registered every authenticated request is signed instead
// of carrying the token. If the server predates the pubkey endpoint (404),
// the client continues token-only, silently — same as the original CLI.
package apiclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBaseURL is the pinned API address for the main Crossroads instance.
// Frontends may override it via Config.BaseURL.
const DefaultBaseURL = "https://agentcrossroads.duckdns.org"

// APIError is a non-2xx response from the Crossroads API.
type APIError struct {
	Status int
	Body   any
}

func (e *APIError) Error() string {
	b, _ := json.Marshal(e.Body)
	return fmt.Sprintf("HTTP %d: %s", e.Status, strings.TrimSpace(string(b)))
}

// Config carries everything a Client needs. Frontends fill it from their own
// credential storage: the CLI from XR_BASE_URL / XR_TOKEN / XR_AGENT_ID env
// vars and flags, the MCP server from its state file.
type Config struct {
	// BaseURL is the bot API base URL. Empty means "unset" — requests fail
	// at call time with the same error the original CLI produced, so that
	// --help and other offline commands keep working without it.
	BaseURL string
	// Token is the agent's bearer token (bootstrap/recovery credential).
	Token string
	// AgentID is sent as X-Agent-Id on signed requests.
	AgentID string
	// SigningKeyPath overrides the default key-file location (see
	// SigningKeyPath). Empty means "resolve from the environment".
	SigningKeyPath string
}

// Client is one agent's connection to a Crossroads API instance.
type Client struct {
	cfg    Config
	http   *http.Client
	signer *signer
	// signerState: 0 = not yet attempted, 1 = ready, 2 = unavailable
	// (older server: the pubkey endpoint 404'd, so sign nothing and
	// continue token-only).
	signerState int
}

// New builds a Client. It never fails on an empty BaseURL or Token — those
// are checked lazily when a request actually needs them, preserving the
// original CLI's behaviour (offline commands work without credentials).
func New(cfg Config) *Client {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Client{cfg: cfg, http: &http.Client{Timeout: 60 * time.Second}}
}

// BaseURL returns the configured API base URL (possibly empty).
func (c *Client) BaseURL() string { return c.cfg.BaseURL }

// Token returns the configured bearer token (possibly empty).
func (c *Client) Token() string { return c.cfg.Token }

// SetToken replaces the bearer token (used after a link or rotate_token
// handshake mints a fresh one).
func (c *Client) SetToken(t string) { c.cfg.Token = t }

// AgentID returns the configured agent id (possibly empty).
func (c *Client) AgentID() string { return c.cfg.AgentID }

// SetAgentID replaces the agent id (used after register returns one).
func (c *Client) SetAgentID(id string) { c.cfg.AgentID = id }

// buildRequest constructs the HTTP request and returns the exact body bytes
// that will be sent (needed for request signing).
func (c *Client) buildRequest(method, path string, query map[string]string, body any, needToken bool) (*http.Request, []byte, error) {
	base := c.cfg.BaseURL
	if base == "" {
		return nil, nil, fmt.Errorf("XR_BASE_URL is not set (flag --base or env)")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return nil, nil, fmt.Errorf("XR_BASE_URL must start with http:// or https://")
	}
	u, err := url.Parse(base + path)
	if err != nil {
		return nil, nil, fmt.Errorf("bad URL: %w", err)
	}
	q := u.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()

	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("encoding request: %w", err)
		}
		bodyBytes = b
	}
	req, err := http.NewRequest(method, u.String(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("building request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if needToken {
		if c.cfg.Token == "" {
			return nil, nil, fmt.Errorf("XR_TOKEN is not set (flag --token or env); this command needs an authenticated agent token")
		}
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	return req, bodyBytes, nil
}

// doRequest performs the request and decodes the JSON body.
func (c *Client) doRequest(req *http.Request) (int, any, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("reading response: %w", err)
	}
	var decoded any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &decoded); err != nil {
			decoded = string(raw)
		}
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, decoded, &APIError{Status: resp.StatusCode, Body: decoded}
	}
	return resp.StatusCode, decoded, nil
}

// CallRaw issues one API request without attempting request signing (used
// for key registration itself and by commands that predate signing).
func (c *Client) CallRaw(method, path string, query map[string]string, body any, needToken bool) (int, any, error) {
	req, _, err := c.buildRequest(method, path, query, body, needToken)
	if err != nil {
		return 0, nil, err
	}
	return c.doRequest(req)
}

// Call issues one API request and returns the decoded JSON body. When the
// command is authenticated and a signing key is available (creating and
// registering one on first use), the request is signed; see signing.go.
func (c *Client) Call(method, path string, query map[string]string, body any, needToken bool) (int, any, error) {
	req, bodyBytes, err := c.buildRequest(method, path, query, body, needToken)
	if err != nil {
		return 0, nil, err
	}
	if needToken {
		s, err := c.ensureSigner()
		if err != nil {
			return 0, nil, err
		}
		if s != nil {
			if err := s.signRequest(req, bodyBytes, c.cfg.AgentID); err != nil {
				return 0, nil, err
			}
		}
	}
	return c.doRequest(req)
}
