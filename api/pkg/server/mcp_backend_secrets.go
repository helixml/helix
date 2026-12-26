package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// sessionSecretService is the narrow server surface SecretsMCPBackend uses to
// open and consume in-chat encrypted credential requests.
type sessionSecretService interface {
	createSessionSecretRequest(ctx context.Context, session *types.Session, title, reason, rawURL string, fields []types.SessionSecretField) (*types.SessionSecretRequest, error)
	consumeSessionSecretRequest(ctx context.Context, session *types.Session, requestID string) (*types.SessionSecretRequest, map[string]string, error)
}

// SecretsMCPBackend serves request_secret and consume_secret: an agent asks the
// user for credentials through an inline encrypted chat card without secrets
// ever entering chat history. Like VisualizationMCPBackend, it is its own
// backend (wired as helix-secrets) rather than part of helix-session so minimal
// org bot instances can collect login credentials without gaining session
// navigation tools.
type SecretsMCPBackend struct {
	store          store.Store
	authorize      SessionAuthorizer
	secretRequests sessionSecretService
	httpServer     *server.StreamableHTTPServer
}

func NewSecretsMCPBackend(s store.Store, svc sessionSecretService, authorize SessionAuthorizer) *SecretsMCPBackend {
	backend := &SecretsMCPBackend{
		store:          s,
		authorize:      authorize,
		secretRequests: svc,
	}

	mcpServer := server.NewMCPServer(
		"Helix Secrets",
		"1.0.0",
		server.WithResourceCapabilities(false, false),
		server.WithLogging(),
	)

	requestSecretTool := mcp.NewTool("request_secret",
		mcp.WithDescription("Ask the user for credentials in a private inline card (one value per single-line input; never combine values in one). "+
			"Open it directly instead of offering or asking the user to paste passwords, tokens, API keys, or 2FA codes into chat. "+
			"For sign-in forms, pass `fields` with non-secret username/email (secret=false) and masked password (secret=true), plus `url` for the sign-in link. "+
			"Returns immediately with `request_id` and status `pending`; end your turn and wait for the `[helix secret]` wakeup message, then call `consume_secret(request_id)` once."),
		mcp.WithString("label", mcp.Required(),
			mcp.Description("Card heading shown to the user, e.g. 'LinkedIn sign-in' or 'Stripe API key'.")),
		mcp.WithString("reason", mcp.Required(),
			mcp.Description("Short explanation of why these credentials are needed.")),
		mcp.WithString("url",
			mcp.Description("Optional https:// sign-in or setup URL shown as a link button on the card.")),
		mcp.WithString("placeholder",
			mcp.Description("Placeholder for single-field requests when `fields` is omitted.")),
		mcp.WithArray("fields",
			mcp.Description("1 to 8 single-line fields shown together in one secure card (e.g. [{\"name\":\"email\",\"label\":\"Email or username\",\"secret\":false,\"autocomplete\":\"username\"},{\"name\":\"password\",\"label\":\"Password\",\"secret\":true,\"autocomplete\":\"off\"}]). Multi-line secrets such as PEM keys are not supported in single-line fields."),
			mcp.Items(map[string]any{
				"type":     "object",
				"required": []string{"name", "label"},
				"properties": map[string]any{
					"name":         map[string]any{"type": "string", "description": "Lowercase snake_case field key returned by consume_secret."},
					"label":        map[string]any{"type": "string", "description": "Human-readable field label."},
					"placeholder":  map[string]any{"type": "string", "description": "Optional input placeholder."},
					"secret":       map[string]any{"type": "boolean", "description": "Set false for non-secret fields like username/email; default true masks input as password."},
					"optional":     map[string]any{"type": "boolean", "description": "Set true if the user may leave this field blank."},
					"autocomplete": map[string]any{"type": "string", "description": "Optional browser autocomplete hint: off, username, new-password, one-time-code."},
				},
			}),
		),
	)
	mcpServer.AddTool(requestSecretTool, backend.handleRequestSecret)

	consumeSecretTool := mcp.NewTool("consume_secret",
		mcp.WithDescription("Retrieve and immediately burn the encrypted credential values submitted by the user for a `request_secret` card in this session. "+
			"One-time use only: reading clears the server ciphertext atomically. Never echo or print secret values in chat messages or logs."),
		mcp.WithString("request_id", mcp.Required(),
			mcp.Description("The `request_id` (ssr_...) returned by `request_secret` and confirmed in the `[helix secret]` wakeup message.")),
	)
	mcpServer.AddTool(consumeSecretTool, backend.handleConsumeSecret)

	backend.httpServer = server.NewStreamableHTTPServer(mcpServer, server.WithStateLess(true))
	return backend
}

// ServeHTTP implements MCPBackend. The session is named by the session_id query
// parameter; for desktop and bot instance keys the auth middleware has already
// bound that parameter to the key's own session.
func (b *SecretsMCPBackend) ServeHTTP(w http.ResponseWriter, r *http.Request, user *types.User) {
	ctx := context.WithValue(r.Context(), "user", user)
	ctx = context.WithValue(ctx, "session_id", r.URL.Query().Get("session_id"))
	b.httpServer.ServeHTTP(w, r.WithContext(ctx))
}

func (b *SecretsMCPBackend) updatableSession(ctx context.Context) (*types.Session, error) {
	sessionID, _ := ctx.Value("session_id").(string)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("session_id is required")
	}
	user, ok := ctx.Value("user").(*types.User)
	if !ok || user == nil {
		return nil, errors.New("not authorized for this session")
	}
	// Require a session-bound agent API key (never an ordinary user/OIDC
	// credential, org-wide collaborator key, or browser embed key) so only the
	// live agent inside this exact session can create or consume secret requests.
	if user.TokenType != types.TokenTypeAPIKey || user.SessionID != sessionID || user.APIKeyType == types.APIkeytypeEmbed {
		return nil, errors.New("session-scoped agent credential required")
	}
	session, err := b.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get session: %w", err)
	}
	if b.authorize == nil {
		return nil, errors.New("not authorized for this session")
	}
	if err := b.authorize(ctx, user, session, types.ActionUpdate); err != nil {
		return nil, errors.New("not authorized for this session")
	}
	return session, nil
}

func (b *SecretsMCPBackend) handleRequestSecret(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if b.secretRequests == nil {
		return mcp.NewToolResultError("secure secret requests are not enabled on this server"), nil
	}
	session, err := b.updatableSession(ctx)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	label, err := request.RequireString("label")
	if err != nil {
		return mcp.NewToolResultError("label is required"), nil
	}
	reason, err := request.RequireString("reason")
	if err != nil {
		return mcp.NewToolResultError("reason is required"), nil
	}
	rawURL := request.GetString("url", "")
	placeholder := request.GetString("placeholder", "")

	var fields []types.SessionSecretField
	args := request.GetArguments()
	if rawFields, exists := args["fields"]; exists && rawFields != nil {
		rawBytes, merr := json.Marshal(rawFields)
		if merr != nil {
			return mcp.NewToolResultError("invalid fields array"), nil
		}
		var parsed []struct {
			Name         string `json:"name"`
			Label        string `json:"label"`
			Placeholder  string `json:"placeholder"`
			Secret       *bool  `json:"secret"`
			Optional     bool   `json:"optional"`
			Autocomplete string `json:"autocomplete"`
		}
		if uerr := json.Unmarshal(rawBytes, &parsed); uerr != nil {
			return mcp.NewToolResultError("invalid fields schema: " + uerr.Error()), nil
		}
		fields = make([]types.SessionSecretField, 0, len(parsed))
		for _, pf := range parsed {
			isSecret := true
			if pf.Secret != nil {
				isSecret = *pf.Secret
			}
			fields = append(fields, types.SessionSecretField{
				Name:         pf.Name,
				Label:        pf.Label,
				Placeholder:  pf.Placeholder,
				Secret:       isSecret,
				Optional:     pf.Optional,
				Autocomplete: pf.Autocomplete,
			})
		}
	}
	if len(fields) == 0 {
		fields = []types.SessionSecretField{
			{
				Name:         "value",
				Label:        strings.TrimSpace(label),
				Placeholder:  strings.TrimSpace(placeholder),
				Secret:       true,
				Autocomplete: "off",
			},
		}
	}

	item, err := b.secretRequests.createSessionSecretRequest(ctx, session, label, reason, rawURL, fields)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	names := make([]string, 0, len(item.Fields))
	for _, f := range item.Fields {
		names = append(names, f.Name)
	}
	out, _ := json.MarshalIndent(map[string]any{
		"request_id": item.ID,
		"status":     item.Status,
		"fields":     names,
		"expires_at": item.ExpiresAt,
		"message":    fmt.Sprintf("Secure credential card opened in chat for %q. End your turn and wait for the submission wakeup, then call consume_secret(request_id=%q).", item.Title, item.ID),
	}, "", "  ")
	return mcp.NewToolResultText(string(out)), nil
}

func (b *SecretsMCPBackend) handleConsumeSecret(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if b.secretRequests == nil {
		return mcp.NewToolResultError("secure secret requests are not enabled on this server"), nil
	}
	session, err := b.updatableSession(ctx)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	requestID, err := request.RequireString("request_id")
	if err != nil {
		return mcp.NewToolResultError("request_id is required"), nil
	}
	item, values, err := b.secretRequests.consumeSessionSecretRequest(ctx, session, strings.TrimSpace(requestID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return mcp.NewToolResultError("secret request not found for this session"), nil
		}
		if errors.Is(err, store.ErrConflict) {
			return mcp.NewToolResultError("secret request has not been submitted yet, has expired, or was already consumed"), nil
		}
		return mcp.NewToolResultError(err.Error()), nil
	}
	out, _ := json.MarshalIndent(map[string]any{
		"request_id": item.ID,
		"status":     item.Status,
		"values":     values,
		"note":       "One-time secret values consumed and erased from server storage. Never echo or print these secret values in chat messages or logs.",
	}, "", "  ")
	return mcp.NewToolResultText(string(out)), nil
}
