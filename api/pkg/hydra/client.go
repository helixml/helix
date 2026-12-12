package hydra

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a client for the Hydra API via Unix socket
type Client struct {
	httpClient *http.Client
	baseURL    string
}

// NewClient creates a new Hydra client that connects via Unix socket
func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return net.Dial("unix", socketPath)
		},
	}

	return &Client{
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   60 * time.Second,
		},
		baseURL: "http://hydra",
	}
}

// RevDialClient is a client that communicates with Hydra via RevDial
type RevDialClient struct {
	connman  connmanInterface
	deviceID string
}

// connmanInterface defines the interface for RevDial connection management
type connmanInterface interface {
	Dial(ctx context.Context, deviceID string) (net.Conn, error)
}

// NewRevDialClient creates a new Hydra client that connects via RevDial
func NewRevDialClient(connman connmanInterface, deviceID string) *RevDialClient {
	return &RevDialClient{
		connman:  connman,
		deviceID: deviceID,
	}
}

// DeviceID returns the device ID used for RevDial connections
func (c *RevDialClient) DeviceID() string {
	return c.deviceID
}

// Ready verifies that RevDial is connected and Hydra can reach Docker.
func (c *RevDialClient) Ready(ctx context.Context) error {
	_, err := c.doRequest(ctx, http.MethodGet, "/ready", nil)
	return err
}

// Health checks if Hydra is healthy
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	httpReq, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/health", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(body))
	}

	var result HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// CreateDevContainer creates a dev container via Unix socket
func (c *Client) CreateDevContainer(ctx context.Context, req *CreateDevContainerRequest) (*DevContainerResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/api/v1/dev-containers", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, createDevContainerError(&APIError{StatusCode: resp.StatusCode, Body: respBody})
	}

	var result DevContainerResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// DeleteDevContainer stops and removes a dev container via Unix socket
func (c *Client) DeleteDevContainer(ctx context.Context, sessionID string) (*DevContainerResponse, error) {
	url := fmt.Sprintf("%s/api/v1/dev-containers/%s", c.baseURL, sessionID)

	httpReq, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(respBody))
	}

	var result DevContainerResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// GetDevContainer gets the status of a dev container via Unix socket
func (c *Client) GetDevContainer(ctx context.Context, sessionID string) (*DevContainerResponse, error) {
	url := fmt.Sprintf("%s/api/v1/dev-containers/%s", c.baseURL, sessionID)

	httpReq, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(respBody))
	}

	var result DevContainerResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

func (c *Client) UpdateDevContainerResources(ctx context.Context, sessionID string, req *UpdateDevContainerResourcesRequest) (*DevContainerResourcesResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	url := fmt.Sprintf("%s/api/v1/dev-containers/%s/resources", c.baseURL, sessionID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(respBody))
	}
	var result DevContainerResourcesResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// ListDevContainers lists all dev containers via Unix socket
func (c *Client) ListDevContainers(ctx context.Context) (*ListDevContainersResponse, error) {
	httpReq, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/api/v1/dev-containers", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(respBody))
	}

	var result ListDevContainersResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// GetGoldenBuildResult returns the latest golden build result for a project via Unix socket.
// Returns nil result with no error if no result is available.
func (c *Client) GetGoldenBuildResult(ctx context.Context, projectID string) (*GoldenBuildResult, error) {
	url := fmt.Sprintf("%s/api/v1/golden-cache/%s/build-result", c.baseURL, projectID)
	httpReq, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // No result available
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(body))
	}
	var result GoldenBuildResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// GetZFSTree returns the ZFS snapshot/clone tree for a project via Unix socket
func (c *Client) GetZFSTree(ctx context.Context, projectID string) (*ZFSTree, error) {
	url := fmt.Sprintf("%s/api/v1/golden-cache/%s/zfs-tree", c.baseURL, projectID)
	httpReq, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(body))
	}
	var tree ZFSTree
	if err := json.NewDecoder(resp.Body).Decode(&tree); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &tree, nil
}

// DeleteGoldenCache removes the golden Docker cache for a project via Unix socket
func (c *Client) DeleteGoldenCache(ctx context.Context, projectID string) error {
	url := fmt.Sprintf("%s/api/v1/golden-cache/%s", c.baseURL, projectID)
	httpReq, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("hydra API error (status %d): %s", resp.StatusCode, string(body))
	}
	return nil
}

// RevDial client methods - these make HTTP requests over RevDial connections

// CreateDevContainer creates a dev container via RevDial
func (c *RevDialClient) CreateDevContainer(ctx context.Context, req *CreateDevContainerRequest) (*DevContainerResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	respBody, err := c.doRequest(ctx, "POST", "/api/v1/dev-containers", body)
	if err != nil {
		return nil, createDevContainerError(err)
	}

	var result DevContainerResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// DeleteDevContainer stops and removes a dev container via RevDial
func (c *RevDialClient) DeleteDevContainer(ctx context.Context, sessionID string) (*DevContainerResponse, error) {
	path := fmt.Sprintf("/api/v1/dev-containers/%s", sessionID)

	respBody, err := c.doRequest(ctx, "DELETE", path, nil)
	if err != nil {
		return nil, err
	}

	var result DevContainerResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// DestroyDevContainer removes a dev container and every on-host resource its
// session owns via RevDial. specTaskID, when set, also removes that task's
// workspace; pass it only when the task is gone.
func (c *RevDialClient) DestroyDevContainer(ctx context.Context, sessionID, specTaskID string) (*DevContainerResponse, error) {
	path := fmt.Sprintf("/api/v1/dev-containers/%s/destroy", url.PathEscape(sessionID))
	if specTaskID != "" {
		path += "?" + url.Values{"spec_task_id": {specTaskID}}.Encode()
	}

	respBody, err := c.doRequest(ctx, "POST", path, nil)
	if err != nil {
		return nil, err
	}

	var result DevContainerResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// DestroyBotHome retires or purges an Org Bot home via RevDial.
func (c *RevDialClient) DestroyBotHome(ctx context.Context, req *DestroyBotHomeRequest) (*DestroyBotHomeResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode destroy bot home request: %w", err)
	}
	respBody, err := c.doRequest(ctx, "POST", "/api/v1/bot-homes/destroy", body)
	if err != nil {
		return nil, err
	}
	var result DestroyBotHomeResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// GetDevContainer gets the status of a dev container via RevDial
func (c *RevDialClient) GetDevContainer(ctx context.Context, sessionID string) (*DevContainerResponse, error) {
	path := fmt.Sprintf("/api/v1/dev-containers/%s", sessionID)

	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}

	var result DevContainerResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

func (c *RevDialClient) UpdateDevContainerResources(ctx context.Context, sessionID string, req *UpdateDevContainerResourcesRequest) (*DevContainerResourcesResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	path := fmt.Sprintf("/api/v1/dev-containers/%s/resources", sessionID)
	respBody, err := c.doRequest(ctx, http.MethodPatch, path, body)
	if err != nil {
		return nil, err
	}
	var result DevContainerResourcesResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// ListDevContainers lists all dev containers via RevDial
func (c *RevDialClient) ListDevContainers(ctx context.Context) (*ListDevContainersResponse, error) {
	respBody, err := c.doRequest(ctx, "GET", "/api/v1/dev-containers", nil)
	if err != nil {
		return nil, err
	}

	var result ListDevContainersResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// GetSystemStats gets system statistics (GPU info, container counts) via RevDial
func (c *RevDialClient) GetSystemStats(ctx context.Context) (*SystemStatsResponse, error) {
	respBody, err := c.doRequest(ctx, "GET", "/api/v1/system/stats", nil)
	if err != nil {
		return nil, err
	}

	var result SystemStatsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// GetVersion returns the Hydra version and registered routes via RevDial
func (c *RevDialClient) GetVersion(ctx context.Context) (*VersionResponse, error) {
	respBody, err := c.doRequest(ctx, "GET", "/api/v1/version", nil)
	if err != nil {
		return nil, err
	}

	var result VersionResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// DevContainerClientsResponse is the response from the /clients endpoint
type DevContainerClientsResponse struct {
	SessionID string            `json:"session_id"`
	Clients   []ConnectedClient `json:"clients"`
}

// ConnectedClient represents a connected WebSocket client
type ConnectedClient struct {
	ID        uint32 `json:"id"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	AvatarURL string `json:"avatar_url,omitempty"`
	Color     string `json:"color"`
	LastX     int32  `json:"last_x"`
	LastY     int32  `json:"last_y"`
	LastSeen  string `json:"last_seen"`
}

// GetDevContainerClients gets connected WebSocket clients for a dev container via RevDial
func (c *RevDialClient) GetDevContainerClients(ctx context.Context, sessionID string) (*DevContainerClientsResponse, error) {
	path := fmt.Sprintf("/api/v1/dev-containers/%s/clients", sessionID)

	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}

	var result DevContainerClientsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// VideoStatsResponse contains video streaming statistics from the desktop server
type VideoStatsResponse struct {
	SessionID string        `json:"session_id"`
	Sources   []SourceStats `json:"sources"`
}

// SourceStats contains statistics for a single shared video source
type SourceStats struct {
	NodeID         uint32              `json:"node_id"`
	Running        bool                `json:"running"`
	ClientCount    int                 `json:"client_count"`
	FramesReceived uint64              `json:"frames_received"`
	FramesDropped  uint64              `json:"frames_dropped"`
	GOPBufferSize  int                 `json:"gop_buffer_size"`
	Clients        []ClientBufferStats `json:"clients"`
}

// ClientBufferStats contains buffer statistics for a single streaming client
type ClientBufferStats struct {
	ClientID   uint64 `json:"client_id"`
	BufferUsed int    `json:"buffer_used"`
	BufferSize int    `json:"buffer_size"`
	BufferPct  int    `json:"buffer_pct"`
}

// GetDevContainerVideoStats gets video streaming statistics for a dev container via RevDial
func (c *RevDialClient) GetDevContainerVideoStats(ctx context.Context, sessionID string) (*VideoStatsResponse, error) {
	path := fmt.Sprintf("/api/v1/dev-containers/%s/video/stats", sessionID)

	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}

	var result VideoStatsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// GetGoldenBuildResult returns the latest golden build result for a project via RevDial.
// Returns nil result with no error if no result is available.
func (c *RevDialClient) GetGoldenBuildResult(ctx context.Context, projectID string) (*GoldenBuildResult, error) {
	path := fmt.Sprintf("/api/v1/golden-cache/%s/build-result", projectID)
	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		// Check if it's a 404 (no result available)
		if strings.Contains(err.Error(), "status 404") {
			return nil, nil
		}
		return nil, err
	}
	var result GoldenBuildResult
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// GetZFSTree returns the ZFS snapshot/clone tree for a project via RevDial.
func (c *RevDialClient) GetZFSTree(ctx context.Context, projectID string) (*ZFSTree, error) {
	path := fmt.Sprintf("/api/v1/golden-cache/%s/zfs-tree", projectID)
	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var tree ZFSTree
	if err := json.Unmarshal(respBody, &tree); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &tree, nil
}

// GetContainerBlkioStats returns cumulative blkio write/read bytes for a container via RevDial.
func (c *RevDialClient) GetContainerBlkioStats(ctx context.Context, sessionID string) (*ContainerBlkioStats, error) {
	path := fmt.Sprintf("/api/v1/dev-containers/%s/blkio", sessionID)
	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var result ContainerBlkioStats
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// GetGoldenCopyProgress returns the current golden cache copy progress via RevDial.
// Returns nil with no error if no copy is in progress.
func (c *RevDialClient) GetGoldenCopyProgress(ctx context.Context, projectID string) (*GoldenCopyProgress, error) {
	path := fmt.Sprintf("/api/v1/golden-cache/%s/copy-progress", projectID)
	respBody, err := c.doRequest(ctx, "GET", path, nil)
	if err != nil {
		if strings.Contains(err.Error(), "status 404") {
			return nil, nil
		}
		return nil, err
	}
	var result GoldenCopyProgress
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// DeleteGoldenCache removes the golden Docker cache for a project via RevDial
func (c *RevDialClient) DeleteGoldenCache(ctx context.Context, projectID string) error {
	path := fmt.Sprintf("/api/v1/golden-cache/%s", projectID)
	_, err := c.doRequest(ctx, "DELETE", path, nil)
	return err
}

// ReconcileGC posts the DB-derived live-set to hydra and returns its report of
// reaped / skipped orphan resources, via RevDial.
func (c *RevDialClient) ReconcileGC(ctx context.Context, req *GCReconcileRequest) (*GCReconcileResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	respBody, err := c.doRequest(ctx, "POST", "/api/v1/gc/reconcile", body)
	if err != nil {
		return nil, err
	}

	var result GCReconcileResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &result, nil
}

// doRequest performs an HTTP request over RevDial
func (c *RevDialClient) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	conn, err := c.connman.Dial(ctx, c.deviceID)
	if err != nil {
		return nil, fmt.Errorf("failed to dial Hydra via RevDial: %w", err)
	}
	defer conn.Close()
	// ctx otherwise only bounds the dial; a hung hydra call would block forever.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}

	httpReq, err := http.NewRequest(method, "http://hydra"+path, reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	if body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}

	if err := httpReq.Write(conn); err != nil {
		return nil, fmt.Errorf("failed to write request: %w", err)
	}

	bufReader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(bufReader, httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", errors.Join(err, ctx.Err()))
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", errors.Join(err, ctx.Err()))
	}

	if resp.StatusCode >= 400 {
		return nil, &APIError{StatusCode: resp.StatusCode, Body: respBody}
	}

	return respBody, nil
}

// APIError is a non-2xx response from hydra.
type APIError struct {
	StatusCode int
	Body       []byte
}

func (e *APIError) Error() string {
	return fmt.Sprintf("hydra API error (status %d): %s", e.StatusCode, string(e.Body))
}

// createDevContainerError turns a failed create into a *BotHomeInUseError when
// hydra refused it because another session holds the bot home.
func createDevContainerError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		return err
	}
	var conflict CreateDevContainerConflict
	if json.Unmarshal(apiErr.Body, &conflict) != nil || conflict.BotHomeHolderSessionID == "" {
		return err
	}
	return &BotHomeInUseError{Key: conflict.BotHomeKey, HolderSessionID: conflict.BotHomeHolderSessionID}
}
