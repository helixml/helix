package openai

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avast/retry-go/v4"
	"github.com/helixml/helix/api/pkg/netguard"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
	openai "github.com/sashabaranov/go-openai"
)

const (
	retries             = 3
	delayBetweenRetries = time.Second

	embeddingRetries = 5
	embeddingDelay   = 3 * time.Second
)

//go:generate mockgen -source $GOFILE -destination openai_client_mocks.go -package $GOPACKAGE

type Client interface {
	CreateChatCompletion(ctx context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error)
	CreateChatCompletionStream(ctx context.Context, request openai.ChatCompletionRequest) (*openai.ChatCompletionStream, error)

	ListModels(ctx context.Context) ([]types.OpenAIModel, error)

	CreateEmbeddings(ctx context.Context, request openai.EmbeddingRequest) (resp openai.EmbeddingResponse, err error)
	CreateFlexibleEmbeddings(ctx context.Context, request types.FlexibleEmbeddingRequest) (types.FlexibleEmbeddingResponse, error)

	APIKey() string
	BaseURL() string

	BillingEnabled() bool
}

// ClientOptions holds optional configuration for the OpenAI client
type ClientOptions struct {
	TLSSkipVerify bool
	// Outbound, when set, restricts which addresses the client may connect
	// to and disables redirect following. Used for tenant-supplied base URLs.
	Outbound *netguard.Policy
}

// New creates a new OpenAI client with the given API key and base URL.
// If models are provided, models will be filtered to only include the provided models.
func New(apiKey string, baseURL string, billingEnabled bool, models ...string) *RetryableClient {
	return NewWithOptions(apiKey, baseURL, billingEnabled, ClientOptions{}, models...)
}

// NewWithOptions creates a new OpenAI client with the given API key, base URL, and options.
// If models are provided, models will be filtered to only include the provided models.
func NewWithOptions(apiKey string, baseURL string, billingEnabled bool, opts ClientOptions, models ...string) *RetryableClient {
	// Strip trailing slash from baseURL to prevent double slashes when concatenating paths
	// e.g., "https://api.example.com/v1/" + "/models" would become ".../v1//models"
	baseURL = strings.TrimSuffix(baseURL, "/")

	config := openai.DefaultConfig(apiKey)
	config.BaseURL = baseURL

	// Clone the default transport to preserve all default settings (timeouts, connection pooling,
	// keep-alives, proxy settings from HTTP_PROXY/HTTPS_PROXY env vars, etc.)
	// This is critical - creating a minimal &http.Transport{} loses proxy settings and other defaults
	// that enterprise environments may depend on.
	transport := http.DefaultTransport.(*http.Transport).Clone()

	// Configure TLS skip verify if enabled
	if opts.TLSSkipVerify {
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true,
		}
		log.Info().
			Str("base_url", baseURL).
			Bool("tls_skip_verify", true).
			Msg("OpenAI client configured with TLS skip verify (TOOLS_TLS_SKIP_VERIFY=true) - will accept any TLS certificate")
	} else {
		log.Debug().
			Str("base_url", baseURL).
			Bool("tls_skip_verify", false).
			Msg("OpenAI client using default TLS verification (set TOOLS_TLS_SKIP_VERIFY=true in .env or extraEnv for enterprise deployments)")
	}

	// Create HTTP client with the configured transport and increased timeout
	httpClient := &http.Client{
		Timeout:   5 * time.Minute, // 5 minute timeout for embedding requests
		Transport: transport,
	}
	if opts.Outbound != nil {
		opts.Outbound.GuardTransport(transport)
		httpClient.CheckRedirect = netguard.NoRedirects
	}

	// Use our interceptor with the custom timeout and universal rate limiter
	rateLimiter := NewUniversalRateLimiter(baseURL)

	config.HTTPClient = &openAIClientInterceptor{
		Client:      *httpClient,
		rateLimiter: rateLimiter,
		baseURL:     baseURL,
	}

	client := openai.NewClientWithConfig(config)

	return &RetryableClient{
		apiClient:      client,
		httpClient:     httpClient,
		baseURL:        baseURL,
		apiKey:         apiKey,
		models:         models,
		billingEnabled: billingEnabled,
		retryDelay:     delayBetweenRetries,
	}
}

type RetryableClient struct {
	apiClient *openai.Client

	httpClient     *http.Client
	baseURL        string
	apiKey         string
	models         []string
	billingEnabled bool
	// retryDelay is the base of retry-go's exponential backoff between chat
	// completion attempts. Always delayBetweenRetries outside tests.
	retryDelay  time.Duration
	isAnthropic bool // true if this client is for an Anthropic-compatible provider
}

// SetIsAnthropic marks this client as an Anthropic-compatible provider.
// This is used to determine the correct API format for model listing.
func (c *RetryableClient) SetIsAnthropic(isAnthropic bool) {
	c.isAnthropic = isAnthropic
}

// APIKey - returns the API key used by the client, used for testing
func (c *RetryableClient) APIKey() string {
	return c.apiKey
}

// BaseURL - returns the base URL used by the client
func (c *RetryableClient) BaseURL() string {
	return c.baseURL
}

// BillingEnabled - returns whether billing is enabled for the client
func (c *RetryableClient) BillingEnabled() bool {
	return c.billingEnabled
}

// trimMessageContent trims trailing whitespace from message content to prevent API errors
func trimMessageContent(request openai.ChatCompletionRequest) openai.ChatCompletionRequest {
	// Create a copy of the request to avoid mutating the original
	trimmedRequest := request
	trimmedRequest.Messages = make([]openai.ChatCompletionMessage, len(request.Messages))

	for i, message := range request.Messages {
		trimmedMessage := message

		// Trim content field
		if trimmedMessage.Content != "" {
			trimmedMessage.Content = strings.TrimSpace(trimmedMessage.Content)
		}

		// Trim MultiContent parts
		if len(trimmedMessage.MultiContent) > 0 {
			trimmedMultiContent := make([]openai.ChatMessagePart, len(trimmedMessage.MultiContent))
			for j, part := range trimmedMessage.MultiContent {
				trimmedPart := part
				if trimmedPart.Type == openai.ChatMessagePartTypeText && trimmedPart.Text != "" {
					trimmedPart.Text = strings.TrimSpace(trimmedPart.Text)
				}
				trimmedMultiContent[j] = trimmedPart
			}
			trimmedMessage.MultiContent = trimmedMultiContent
		}

		trimmedRequest.Messages[i] = trimmedMessage
	}

	return trimmedRequest
}

func (c *RetryableClient) CreateChatCompletion(ctx context.Context, request openai.ChatCompletionRequest) (resp openai.ChatCompletionResponse, err error) {
	if err := c.validateModel(request.Model); err != nil {
		return openai.ChatCompletionResponse{}, err
	}

	// Trim trailing whitespace from message content to prevent API errors
	request = trimMessageContent(request)

	// Use native genai SDK for Google providers
	if isGoogleProvider(c.baseURL) {
		resp, err = c.createGoogleChatCompletion(ctx, request)
		return resp, asProviderError(err, nil)
	}

	// Perform request with retries
	ctx, captured := withProviderHeaderCapture(ctx)
	err = retry.Do(func() error {
		captured.reset()
		resp, err = c.apiClient.CreateChatCompletion(ctx, request)
		if err != nil {
			return c.classifyRequestError(err, request.Model)
		}

		return nil
	},
		retry.Attempts(retries),
		retry.Delay(c.retryDelay),
		retry.LastErrorOnly(true),
		retry.Context(ctx),
	)

	return resp, captured.wrap(err)
}

// classifyRequestError decides whether a failed provider request is worth
// retrying, and logs the cases an operator needs to see. Shared by the
// streaming and non-streaming paths so the two cannot drift apart.
//
// Retryable: 429 (rate limit), any 5xx (the provider or the proxy in front of
// it is unhealthy — a Caddy `502 upstream unavailable` while a vLLM backend
// restarts is the case that motivated this), and anything unrecognised, which
// is usually a transport error and worth one more attempt. Not retryable: TLS
// trust failures and 4xx other than 429, which fail identically however many
// times we ask.
func (c *RetryableClient) classifyRequestError(err error, model string) error {
	errStr := err.Error()

	// Check for TLS certificate errors - these are common in enterprise environments
	if strings.Contains(errStr, "x509") || strings.Contains(errStr, "certificate") || strings.Contains(errStr, "tls:") {
		log.Error().
			Err(err).
			Str("base_url", c.baseURL).
			Str("model", model).
			Msg("TLS CERTIFICATE ERROR - Set TOOLS_TLS_SKIP_VERIFY=true (in .env for Docker Compose, or extraEnv in Helm chart) for enterprise/internal TLS certificates")
		return retry.Unrecoverable(err)
	}

	if status := ProviderStatusCode(err); status > 0 {
		switch {
		case status == http.StatusTooManyRequests:
			log.Warn().
				Str("error", errStr).
				Str("base_url", c.baseURL).
				Msg("Received 429 error, will retry with backoff")
			return err // Allow retry
		case status >= 500:
			// Includes Anthropic's non-standard 529 "Overloaded".
			log.Warn().
				Str("error", errStr).
				Str("base_url", c.baseURL).
				Int("status", status).
				Msg("Received upstream error, will retry with backoff")
			return err // Allow retry
		case status >= 400:
			return retry.Unrecoverable(err)
		}
		return err
	}

	// No typed status available. Fall back to the message, ordered so 429 is
	// tested before the general 4xx rejection.
	if strings.Contains(errStr, "429") {
		log.Warn().
			Str("error", errStr).
			Str("base_url", c.baseURL).
			Msg("Received 429 error, will retry with backoff")
		return err // Allow retry
	}

	if strings.Contains(errStr, "401 Unauthorized") || strings.Contains(errStr, "404") || strings.Contains(errStr, "400") {
		return retry.Unrecoverable(err)
	}

	return err
}

func (c *RetryableClient) CreateChatCompletionStream(ctx context.Context, request openai.ChatCompletionRequest) (*openai.ChatCompletionStream, error) {
	if err := c.validateModel(request.Model); err != nil {
		return nil, err
	}

	// Trim trailing whitespace from message content to prevent API errors
	request = trimMessageContent(request)

	// Use native genai SDK for Google providers
	if isGoogleProvider(c.baseURL) {
		stream, err := c.createGoogleChatCompletionStream(ctx, request)
		return stream, asProviderError(err, nil)
	}

	// Always include usage
	if request.StreamOptions == nil {
		request.StreamOptions = &openai.StreamOptions{}
	}

	request.StreamOptions.IncludeUsage = true

	// Opening the stream is retried on the same terms as a non-streaming call.
	// This path carries every coding agent's traffic, so leaving it unretried
	// meant a momentary upstream 502 killed the agent's whole turn — the
	// harness saw a hard error on the first attempt and had only its own (much
	// shorter) client-side budget to recover with.
	//
	// Only ESTABLISHMENT is retried. Once the server has accepted the request
	// and started emitting deltas, re-issuing it would duplicate tokens the
	// caller has already consumed, so a mid-stream failure stays the caller's
	// problem.
	ctx, captured := withProviderHeaderCapture(ctx)
	var stream *openai.ChatCompletionStream
	err := retry.Do(func() error {
		captured.reset()
		var streamErr error
		stream, streamErr = c.apiClient.CreateChatCompletionStream(ctx, request)
		if streamErr != nil {
			return c.classifyRequestError(streamErr, request.Model)
		}
		return nil
	},
		retry.Attempts(retries),
		retry.Delay(c.retryDelay),
		retry.LastErrorOnly(true),
		retry.Context(ctx),
	)
	if err != nil {
		return nil, captured.wrap(err)
	}

	return stream, nil
}

func (c *RetryableClient) validateModel(model string) error {
	if len(c.models) > 0 {
		if !slices.Contains(c.models, model) {
			return fmt.Errorf("model %s is not in the list of allowed models", model)
		}
	}

	return nil
}

// TODO: just use OpenAI client's ListModels function and separate this from TogetherAI
func (c *RetryableClient) ListModels(ctx context.Context) ([]types.OpenAIModel, error) {
	var (
		models []types.OpenAIModel
		err    error
	)

	switch {
	case isGoogleProvider(c.baseURL):
		models, err = c.listGoogleModels(ctx)
		if err != nil {
			log.Error().Err(err).Msg("failed to list models from Google")
			return nil, err
		}
	case c.isAnthropic:
		models, err = c.listAnthropicModels(ctx)
		if err != nil {
			log.Error().Err(err).Msg("failed to list models from Anthropic")
			return nil, err
		}
	default:
		models, err = c.listOpenAIModels(ctx)
		if err != nil {
			log.Error().Err(err).Msg("failed to list models from OpenAI compatible API")
			return nil, err
		}
	}

	// Remove audio, tts models
	models = filterUnsupportedModels(models)

	// Sort models: llama-33-70b-instruct models first, then other llama models, then meta-llama/* models, then the rest
	sort.Slice(models, func(i, j int) bool {
		// First priority: any XXX/llama-33-70b-instruct model
		iIsLlama33_70b := strings.Contains(strings.ToLower(models[i].ID), "llama-33-70b-instruct")
		jIsLlama33_70b := strings.Contains(strings.ToLower(models[j].ID), "llama-33-70b-instruct")

		if iIsLlama33_70b && !jIsLlama33_70b {
			return true
		}
		if !iIsLlama33_70b && jIsLlama33_70b {
			return false
		}

		// Second priority: meta-llama/Llama-3.3-70B-Instruct-Turbo
		if models[i].ID == "meta-llama/Llama-3.3-70B-Instruct-Turbo" {
			return true
		}
		if models[j].ID == "meta-llama/Llama-3.3-70B-Instruct-Turbo" {
			return false
		}

		// Third priority: Meta-Llama 3.1 models
		iIsMetaLlama31 := strings.HasPrefix(models[i].ID, "meta-llama/Meta-Llama-3.1")
		jIsMetaLlama31 := strings.HasPrefix(models[j].ID, "meta-llama/Meta-Llama-3.1")

		if iIsMetaLlama31 && !jIsMetaLlama31 {
			return true
		}
		if !iIsMetaLlama31 && jIsMetaLlama31 {
			return false
		}

		// Fourth priority: Other Meta-Llama models
		iIsMetaLlama := strings.HasPrefix(models[i].ID, "meta-llama/")
		jIsMetaLlama := strings.HasPrefix(models[j].ID, "meta-llama/")

		if iIsMetaLlama && !jIsMetaLlama {
			return true
		}
		if !iIsMetaLlama && jIsMetaLlama {
			return false
		}

		// Fifth priority: any llama prefix model
		iIsLlama := strings.Contains(strings.ToLower(models[i].ID), "llama")
		jIsLlama := strings.Contains(strings.ToLower(models[j].ID), "llama")

		if iIsLlama && !jIsLlama {
			return true
		}
		if !iIsLlama && jIsLlama {
			return false
		}

		// Finally: alphabetical order
		return models[i].ID < models[j].ID
	})

	models = applyOpenAIDallEFilter(models, c.baseURL)

	// Set the enabled field to true if the model is in the list of allowed models
	for i := range models {
		models[i].Enabled = modelEnabled(models[i], c.models)
	}

	return models, nil
}

// isOpenAIProvider reports whether the base URL points at OpenAI proper (as
// opposed to any OpenAI-compatible aggregator like Scaleway, Together, Groq).
func isOpenAIProvider(baseURL string) bool {
	return strings.Contains(baseURL, "api.openai.com")
}

// applyOpenAIDallEFilter works around OpenAI returning models such as dall-e-3
// on /models that can't take chat completions. It ONLY applies to real
// api.openai.com endpoints. Other OpenAI-compatible providers legitimately
// serve non-gpt models (llama, qwen, mistral, glm, ...) and must be returned
// untouched, even when their catalogue happens to include a gpt-prefixed id
// like gpt-oss-120b. Previously the mere presence of a gpt- model triggered the
// filter for any provider, collapsing a full catalogue down to that one model.
func applyOpenAIDallEFilter(models []types.OpenAIModel, baseURL string) []types.OpenAIModel {
	if !isOpenAIProvider(baseURL) {
		return models
	}

	hasGPTModel := false
	for _, m := range models {
		if strings.HasPrefix(m.ID, "gpt-") {
			hasGPTModel = true
			break
		}
	}
	if !hasGPTModel {
		return models
	}

	filteredModels := make([]types.OpenAIModel, 0)
	for _, m := range models {
		if strings.HasPrefix(m.ID, "text-embedding-") {
			m.Type = "embed"
			filteredModels = append(filteredModels, m)
		} else if strings.HasPrefix(m.ID, "gpt-") || strings.HasPrefix(m.ID, "o3") || strings.HasPrefix(m.ID, "o1") || strings.HasPrefix(m.ID, "o4") {
			// Type chat is needed for the UI to correctly allow filtering.
			m.Type = "chat"
			m.ContextLength = getOpenAIModelContextLength(m.ID)
			filteredModels = append(filteredModels, m)
		}
	}
	return filteredModels
}

func (c *RetryableClient) listOpenAIModels(ctx context.Context) ([]types.OpenAIModel, error) {
	url := c.baseURL + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request to provider's models endpoint: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	// Log Transport state for debugging TLS issues with database-configured providers
	tlsSkipVerify := false
	transportType := "nil (using DefaultTransport)"
	if c.httpClient.Transport != nil {
		if t, ok := c.httpClient.Transport.(*http.Transport); ok {
			transportType = "*http.Transport"
			if t.TLSClientConfig != nil {
				tlsSkipVerify = t.TLSClientConfig.InsecureSkipVerify
			}
		} else {
			transportType = fmt.Sprintf("%T", c.httpClient.Transport)
		}
	}
	log.Trace().
		Str("url", url).
		Str("base_url", c.baseURL).
		Str("transport_type", transportType).
		Bool("tls_skip_verify", tlsSkipVerify).
		Msg("listOpenAIModels: transport config for direct httpClient.Do request")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		errStr := err.Error()
		// Check for TLS certificate errors
		if strings.Contains(errStr, "x509") || strings.Contains(errStr, "certificate") || strings.Contains(errStr, "tls:") {
			log.Error().
				Err(err).
				Str("url", url).
				Str("transport_type", transportType).
				Bool("tls_skip_verify_configured", tlsSkipVerify).
				Msg("LISTMODELS TLS CERTIFICATE ERROR - If tls_skip_verify_configured=false, TOOLS_TLS_SKIP_VERIFY env var was not set or not applied to this client")
		}
		return nil, fmt.Errorf("failed to send request to provider's models endpoint: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Include the response body in the error message so users see what the
		// provider actually said (e.g. "Invalid API Key"). Matches the pattern
		// used in listAnthropicModels.
		errBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("failed to get models from '%s' provider: %s - %s", url, resp.Status, string(errBody))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response from provider's models endpoint: %w", err)
	}

	// Log the response body for debugging purposes
	log.Trace().Str("base_url", c.baseURL).Msg("Response from provider's models endpoint")
	log.Trace().RawJSON("response_body", body).Msg("Models response")

	var models []types.OpenAIModel
	var rawResponse struct {
		Data []types.OpenAIModel `json:"data"`
	}
	err = json.Unmarshal(body, &rawResponse)
	if err == nil && len(rawResponse.Data) > 0 {
		models = rawResponse.Data
	} else {
		// If unmarshaling into the struct with "data" field fails, try unmarshaling directly into the slice
		// This is how together.ai returns their models
		err = json.Unmarshal(body, &models)
		if err != nil {
			return nil, fmt.Errorf("failed to unmarshal response from provider's models endpoint (%s): %w, %s", url, err, string(body))
		}
	}

	return models, nil
}

func (c *RetryableClient) CreateEmbeddings(ctx context.Context, request openai.EmbeddingRequest) (resp openai.EmbeddingResponse, err error) {
	// Perform request with retries
	err = retry.Do(func() error {
		resp, err = c.apiClient.CreateEmbeddings(ctx, request)
		if err != nil {
			if strings.Contains(err.Error(), "401 Unauthorized") {
				return retry.Unrecoverable(err)
			}

			// Handle 429 and 529 errors with retries for all providers
			if strings.Contains(err.Error(), "429") {
				log.Warn().
					Str("error", err.Error()).
					Str("base_url", c.baseURL).
					Msg("Received 429 error in embeddings, will retry with backoff")
				return err // Allow retry
			}

			// Handle 529 (Overloaded) errors with retries for all providers
			if strings.Contains(err.Error(), "529") {
				log.Warn().
					Str("error", err.Error()).
					Str("base_url", c.baseURL).
					Msg("Received 529 overloaded error in embeddings, will retry with backoff")
				return err // Allow retry
			}

			return err
		}
		return nil
	},
		retry.Attempts(embeddingRetries),
		retry.Delay(embeddingDelay),
		retry.Context(ctx),
	)

	return
}

func (c *RetryableClient) CreateFlexibleEmbeddings(ctx context.Context, request types.FlexibleEmbeddingRequest) (types.FlexibleEmbeddingResponse, error) {
	url := c.baseURL + "/embeddings"

	var responseBody types.FlexibleEmbeddingResponse
	var err error

	// Ensure encoding_format is "float" so we get []float32 back (not base64 strings)
	if request.EncodingFormat == "" {
		request.EncodingFormat = "float"
	}

	// Marshal the request to JSON
	requestBody, err := json.Marshal(request)
	if err != nil {
		return responseBody, fmt.Errorf("failed to marshal request: %w", err)
	}

	// Perform request with retries
	err = retry.Do(func() error {
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(requestBody))
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.apiKey)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("failed to send request: %w", err)
		}
		defer resp.Body.Close()

		respBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			return fmt.Errorf("failed to read response body: %w", err)
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			// For 401 errors, don't retry
			if resp.StatusCode == 401 {
				return retry.Unrecoverable(fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBytes)))
			}

			// Handle 429 and 529 errors with retries for all providers
			if resp.StatusCode == 429 {
				log.Warn().
					Int("status_code", resp.StatusCode).
					Str("base_url", c.baseURL).
					Msg("Received 429 error in flexible embeddings, will retry with backoff")
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBytes)) // Allow retry
			}

			// Handle 529 (Overloaded) errors with retries for all providers
			if resp.StatusCode == 529 {
				log.Warn().
					Int("status_code", resp.StatusCode).
					Str("base_url", c.baseURL).
					Msg("Received 529 overloaded error in flexible embeddings, will retry with backoff")
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBytes)) // Allow retry
			}

			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBytes))
		}

		// Parse the response
		if err := json.Unmarshal(respBytes, &responseBody); err != nil {
			return fmt.Errorf("failed to unmarshal response: %w", err)
		}

		return nil
	},
		retry.Attempts(embeddingRetries),
		retry.Delay(embeddingDelay),
		retry.Context(ctx),
	)

	return responseBody, err
}

type openAIClientInterceptor struct {
	http.Client
	rateLimiter *UniversalRateLimiter
	baseURL     string
}

// Do intercepts requests to the OpenAI API and modifies the body to be compatible with TogetherAI,
// or others, and implements universal rate limiting for all providers
func (c *openAIClientInterceptor) Do(req *http.Request) (*http.Response, error) {
	if vals, ok := GetContextValues(req.Context()); ok && vals.RequestID != "" {
		req.Header.Set(types.RequestIDHeader, vals.RequestID)
	}

	// Log TLS configuration state for debugging enterprise deployments
	// This helps diagnose when TOOLS_TLS_SKIP_VERIFY isn't being applied correctly
	tlsSkipVerify := false
	transportType := "nil (using DefaultTransport)"
	if c.Client.Transport != nil {
		if t, ok := c.Client.Transport.(*http.Transport); ok {
			transportType = "*http.Transport"
			if t.TLSClientConfig != nil {
				tlsSkipVerify = t.TLSClientConfig.InsecureSkipVerify
			}
		} else {
			transportType = fmt.Sprintf("%T", c.Client.Transport)
		}
	}
	log.Debug().
		Str("url", req.URL.String()).
		Str("host", req.URL.Host).
		Str("transport_type", transportType).
		Bool("tls_skip_verify", tlsSkipVerify).
		Msg("OpenAI interceptor making request with Transport config")

	// Handle rate limiting for all providers
	if c.rateLimiter != nil {
		// Estimate tokens needed for the request
		tokensNeeded := c.estimateRequestTokens(req)

		// Wait for tokens if needed
		if err := c.rateLimiter.WaitForTokens(req.Context(), tokensNeeded); err != nil {
			return nil, fmt.Errorf("rate limiter error: %w", err)
		}

		log.Debug().
			Int64("tokens_estimated", tokensNeeded).
			Str("url", req.URL.String()).
			Msg("Rate limiter approved request")
	}

	// Handle TogetherAI embedding request modifications
	if req.URL.Host == "api.together.xyz" && req.URL.Path == "/v1/embeddings" && req.Body != nil {
		// Parse the original embedding request body
		embeddingRequest := openai.EmbeddingRequest{}
		if err := json.NewDecoder(req.Body).Decode(&embeddingRequest); err != nil {
			return nil, fmt.Errorf("failed to decode embedding request body: %w", err)
		}
		req.Body.Close()

		// Create a new request with the modified body
		type togetherEmbeddingRequest struct {
			Model string `json:"model"`
			Input any    `json:"input"`
		}
		togetherRequest := togetherEmbeddingRequest{
			Model: string(embeddingRequest.Model),
			Input: embeddingRequest.Input,
		}

		newBytes, err := json.Marshal(togetherRequest)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal together embedding request: %w", err)
		}

		newReq, err := http.NewRequestWithContext(req.Context(), req.Method, req.URL.String(), bytes.NewBuffer(newBytes))
		if err != nil {
			return nil, fmt.Errorf("failed to create new request: %w", err)
		}
		newReq.Header = req.Header

		togetherResp, togetherErr := c.Client.Do(newReq)
		if togetherErr != nil {
			errStr := togetherErr.Error()
			if strings.Contains(errStr, "x509") || strings.Contains(errStr, "certificate") || strings.Contains(errStr, "tls:") {
				log.Error().
					Err(togetherErr).
					Str("url", newReq.URL.String()).
					Str("transport_type", transportType).
					Bool("tls_skip_verify_configured", tlsSkipVerify).
					Msg("TOGETHERAI INTERCEPTOR TLS CERTIFICATE ERROR")
			}
		}
		return togetherResp, togetherErr
	}

	// Make the request
	resp, err := c.Client.Do(req)
	if err != nil {
		errStr := err.Error()
		// Check for TLS certificate errors - these are common in enterprise environments
		if strings.Contains(errStr, "x509") || strings.Contains(errStr, "certificate") || strings.Contains(errStr, "tls:") {
			log.Error().
				Err(err).
				Str("url", req.URL.String()).
				Str("host", req.URL.Host).
				Str("transport_type", transportType).
				Bool("tls_skip_verify_configured", tlsSkipVerify).
				Msg("OPENAI INTERCEPTOR TLS CERTIFICATE ERROR - Transport state shows whether TOOLS_TLS_SKIP_VERIFY was applied. If tls_skip_verify_configured=false, the env var was not set correctly.")
		}
		return resp, err
	}

	// Some providers (e.g. Together AI) use "reasoning" as the JSON field name
	// for thinking model output, while the go-openai library expects
	// "reasoning_content" (DeepSeek's convention). Rewrite on the fly so the
	// field deserializes correctly regardless of which convention the upstream
	// provider uses.
	//
	// Only route successful (2xx) responses through the line-buffered mapper.
	// Error bodies are often non-JSON; the structured compatibility rewrite
	// below leaves those untouched so go-openai can report the provider status.
	if resp != nil && resp.Body != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		resp.Body = &reasoningFieldMapper{ReadCloser: resp.Body}
	}
	if resp != nil && resp.StatusCode >= 400 {
		normalizeProviderErrorBody(resp)
	}

	recordProviderResponse(req.Context(), resp)

	// Handle rate limiting for all provider responses
	if c.rateLimiter != nil {
		// Update rate limiter from response headers
		c.rateLimiter.UpdateFromHeaders(resp.Header)

		// Handle 429 and 529 errors
		if resp.StatusCode == 429 {
			// Log the body, not just the status. OpenAI returns 429 both for
			// ordinary throttling ("rate_limit_exceeded") and for an account
			// with no credit left ("insufficient_quota") — indistinguishable
			// from the status code alone, and the difference is the difference
			// between "retry later" and "nobody can run inference until this
			// account is topped up".
			log.Warn().
				Str("url", req.URL.String()).
				Int("status_code", resp.StatusCode).
				Str("body", peekResponseBody(resp)).
				Msg("Received 429 Too Many Requests")

			c.rateLimiter.Handle429Error(resp.Header)
			// Return the 429 error so retry logic can handle it
		}

		// Handle 529 (Overloaded) errors
		if resp.StatusCode == 529 {
			log.Warn().
				Str("url", req.URL.String()).
				Int("status_code", resp.StatusCode).
				Str("body", peekResponseBody(resp)).
				Msg("Received 529 Overloaded")

			// For 529 errors, we can also use the same backoff logic as 429
			c.rateLimiter.Handle429Error(resp.Header)
			// Return the 529 error so retry logic can handle it
		}

		// The provider accepted the request, so the backoff ladder has done its
		// job — reset it. Without this the ladder only ever climbs, and a single
		// 429 hours ago would still be throttling healthy traffic.
		//
		// Only 2xx counts as acceptance. A 500/502/503 is not the provider
		// coping: an overloaded one alternating 503 and 429 would otherwise be
		// knocked back to the base rung on every other response.
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			c.rateLimiter.HandleSuccess()
		}
	}

	return resp, err
}

// peekErrorBodyLimit bounds how much of an upstream error body we read for
// logging. Provider error payloads are small; anything larger is not a
// diagnostic, it is log spam.
const peekErrorBodyLimit = 2048

// normalizeErrorBodyLimit caps how much of an upstream error body we buffer
// when checking for a flat vLLM-style {"object":"error",...} envelope. Pydantic
// validation errors from vLLM routinely exceed 2 KiB (e.g. 20-30 KiB), so using
// peekErrorBodyLimit here truncates valid JSON and prevents normalization.
const normalizeErrorBodyLimit = 256 * 1024

// normalizeProviderErrorBody wraps the top-level error object returned by
// vLLM-compatible providers in the OpenAI error envelope expected by the SDK.
func normalizeProviderErrorBody(resp *http.Response) {
	body, truncated, err := peekResponseBodyBytes(resp, normalizeErrorBodyLimit)
	if err != nil || truncated || len(body) == 0 {
		return
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil || raw["error"] != nil {
		return
	}
	var object string
	if json.Unmarshal(raw["object"], &object) != nil || object != "error" {
		return
	}
	var apiErr openai.APIError
	if json.Unmarshal(body, &apiErr) != nil || apiErr.Message == "" {
		return
	}
	message := strings.ToLower(apiErr.Message)
	if resp.StatusCode == http.StatusBadRequest && strings.Contains(message, "context length") &&
		(strings.Contains(message, "longer than") || strings.Contains(message, "maximum")) {
		apiErr.Type = "invalid_request_error"
		apiErr.Code = "context_length_exceeded"
	}
	normalized, err := json.Marshal(openai.ErrorResponse{Error: &apiErr})
	if err != nil {
		return
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(normalized))
	resp.ContentLength = int64(len(normalized))
	if resp.Header != nil {
		resp.Header.Del("Content-Length")
	}
}

// peekResponseBody returns the start of resp.Body for logging and leaves the
// body fully readable by the caller — the response is handed back to go-openai,
// which still needs to parse the error out of it.
func peekResponseBody(resp *http.Response) string {
	body, _, err := peekResponseBodyBytes(resp, peekErrorBodyLimit)
	if err != nil && len(body) == 0 {
		return fmt.Sprintf("<unreadable: %v>", err)
	}
	return strings.TrimSpace(string(body))
}

// peekResponseBodyBytes reads up to limit bytes from resp.Body and splices the
// consumed bytes back in front of whatever remains so callers still see the
// complete body. truncated reports whether the body exceeded limit bytes.
func peekResponseBodyBytes(resp *http.Response, limit int64) ([]byte, bool, error) {
	if resp == nil || resp.Body == nil {
		return nil, false, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if len(body) > 0 {
		origBody := resp.Body
		resp.Body = struct {
			io.Reader
			io.Closer
		}{
			Reader: io.MultiReader(bytes.NewReader(body), origBody),
			Closer: origBody,
		}
	}
	if int64(len(body)) > limit {
		return body[:limit], true, err
	}
	return body, false, err
}

// reasoningFieldMapper wraps a response body and rewrites the "reasoning"
// JSON field to "reasoning_content" so the go-openai library can deserialize
// it. Some providers (e.g. Together AI) use "reasoning" while the library
// expects "reasoning_content". Works for both streaming (SSE) and
// non-streaming responses by line-buffering and doing proper JSON parsing.
type reasoningFieldMapper struct {
	io.ReadCloser
	scanner *bufio.Scanner
	buf     []byte
	done    bool
	readErr error
}

func (r *reasoningFieldMapper) Read(p []byte) (int, error) {
	// Drain buffered output from previous scan
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		r.buf = r.buf[n:]
		if len(r.buf) == 0 && r.done {
			return n, r.readErr
		}
		return n, nil
	}
	if r.done {
		return 0, r.readErr
	}

	if r.scanner == nil {
		r.scanner = bufio.NewScanner(r.ReadCloser)
		r.scanner.Buffer(make([]byte, 0, 256*1024), 1024*1024)
	}

	if !r.scanner.Scan() {
		r.done = true
		if err := r.scanner.Err(); err != nil {
			r.readErr = err
		} else {
			r.readErr = io.EOF
		}
		return 0, r.readErr
	}

	line := r.scanner.Text()
	transformed := renameReasoningField(line)
	r.buf = []byte(transformed + "\n")

	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// renameReasoningField parses a line that may contain JSON (either a raw JSON
// body or an SSE "data: {json}" line) and renames any top-level "reasoning"
// keys inside choice message/delta objects to "reasoning_content".
func renameReasoningField(line string) string {
	jsonStr := line
	prefix := ""

	if strings.HasPrefix(line, "data: ") {
		jsonStr = line[6:]
		prefix = "data: "
	}

	if len(jsonStr) == 0 || jsonStr[0] != '{' {
		return line
	}

	var obj map[string]any
	if err := json.Unmarshal([]byte(jsonStr), &obj); err != nil {
		return line
	}

	if !renameReasoningInChoices(obj) {
		return line
	}

	out, err := json.Marshal(obj)
	if err != nil {
		return line
	}
	return prefix + string(out)
}

// renameReasoningInChoices walks into choices[].message and choices[].delta,
// renaming "reasoning" to "reasoning_content". Returns true if any rename
// was performed.
func renameReasoningInChoices(obj map[string]any) bool {
	choices, ok := obj["choices"].([]any)
	if !ok {
		return false
	}

	changed := false
	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"message", "delta"} {
			msg, ok := choice[key].(map[string]any)
			if !ok {
				continue
			}
			if val, has := msg["reasoning"]; has {
				msg["reasoning_content"] = val
				delete(msg, "reasoning")
				changed = true
			}
		}
	}
	return changed
}

// estimateRequestTokens estimates the number of tokens needed for a request
func (c *openAIClientInterceptor) estimateRequestTokens(req *http.Request) int64 {
	if req.Body == nil {
		return 100 // Default estimate for requests without body
	}

	// Read the body to estimate tokens
	bodyBytes, err := io.ReadAll(req.Body)
	if err != nil {
		return 1000 // Conservative estimate if we can't read the body
	}

	// Restore the body for the actual request
	req.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

	// Parse the request to get the actual content
	var chatRequest openai.ChatCompletionRequest
	if err := json.Unmarshal(bodyBytes, &chatRequest); err != nil {
		// If we can't parse as chat completion, use the raw body size
		return EstimateTokens(string(bodyBytes))
	}

	// Estimate tokens from messages
	var totalTokens int64
	for _, message := range chatRequest.Messages {
		totalTokens += EstimateTokens(message.Content)

		// Handle multi-content messages
		for _, part := range message.MultiContent {
			if part.Type == openai.ChatMessagePartTypeText {
				totalTokens += EstimateTokens(part.Text)
			}
		}
	}

	// Add some buffer for the request overhead
	totalTokens += 50

	// Ensure minimum token estimate
	if totalTokens < 10 {
		totalTokens = 10
	}

	return totalTokens
}
