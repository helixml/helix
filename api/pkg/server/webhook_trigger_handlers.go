package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"

	"github.com/rs/zerolog/log"
)

// webhookTriggerSecretHeader carries a trigger's webhook secret. The secret is
// also accepted as the HTTP basic-auth password (Azure DevOps service hooks
// support basic auth natively) or as the "token" query parameter, which is
// what the advertised WebhookURL embeds.
const webhookTriggerSecretHeader = "X-Helix-Webhook-Secret"

var errWebhookTriggerUnauthorized = errors.New("invalid or missing webhook secret")

// webhookTriggerHandler - webhook trigger handler for Azure DevOps, GitHub, etc.
// Body can be dynamic and configuration will be looked up through the trigger configuration ID.
// The request must carry the trigger's webhook secret; the payload runs as the
// app owner, so an unauthenticated delivery would let anyone drive the agent.
func (s *HelixAPIServer) webhookTriggerHandler(w http.ResponseWriter, r *http.Request) {
	id := getID(r)

	triggerConfig, err := s.Store.GetTriggerConfiguration(r.Context(), &store.GetTriggerConfigurationQuery{
		ID: id,
	})
	if err != nil {
		writeErrResponse(w, err, http.StatusNotFound)
		return
	}

	if !webhookTriggerRequestAuthorized(triggerConfig, r) {
		log.Warn().Str("trigger_config_id", triggerConfig.ID).Msg("rejected webhook trigger delivery without a valid secret")
		writeErrResponse(w, errWebhookTriggerUnauthorized, http.StatusUnauthorized)
		return
	}

	defer r.Body.Close()

	bts, err := io.ReadAll(r.Body)
	if err != nil {
		writeErrResponse(w, err, http.StatusInternalServerError)
		return
	}

	log.Debug().
		Str("trigger_config_id", triggerConfig.ID).
		Str("trigger_config_app_id", triggerConfig.AppID).
		Msgf("Received webhook trigger for trigger configuration %s", id)

	err = s.trigger.ProcessWebhook(r.Context(), triggerConfig, bts)
	if err != nil {
		writeErrResponse(w, err, http.StatusInternalServerError)
		return
	}

	writeResponse(w, nil, http.StatusOK)
}

// webhookTriggerSecret returns the configured webhook secret, or "" when the
// trigger does not accept webhook deliveries (wrong type or disabled) or has
// no secret yet.
func webhookTriggerSecret(triggerConfig *types.TriggerConfiguration) string {
	if triggerConfig.Trigger.AzureDevOps != nil && triggerConfig.Trigger.AzureDevOps.Enabled {
		return triggerConfig.Trigger.AzureDevOps.WebhookSecret
	}
	return ""
}

// webhookTriggerRequestAuthorized reports whether r presents the trigger's
// webhook secret. A trigger without a secret accepts nothing.
func webhookTriggerRequestAuthorized(triggerConfig *types.TriggerConfiguration, r *http.Request) bool {
	secret := webhookTriggerSecret(triggerConfig)
	if secret == "" {
		return false
	}
	candidates := []string{r.Header.Get(webhookTriggerSecretHeader), r.URL.Query().Get("token")}
	if _, password, ok := r.BasicAuth(); ok {
		candidates = append(candidates, password)
	}
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		candidates = append(candidates, bearer)
	}
	for _, candidate := range candidates {
		if candidate != "" && hmac.Equal([]byte(candidate), []byte(secret)) {
			return true
		}
	}
	return false
}

func generateWebhookTriggerSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate webhook secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ensureWebhookTriggerSecret sets an Azure DevOps trigger's webhook secret
// server-side. Any secret in trigger itself is client input and is ignored:
// previous's secret is kept when it has one (so an edit, or a disable and
// re-enable, never invalidates the URL already configured upstream), and an
// enabled trigger without one gets a new secret. Pass previous == nil for a
// new trigger. It reports whether the secret changed from previous.
func ensureWebhookTriggerSecret(trigger *types.Trigger, previous *types.Trigger) (bool, error) {
	if trigger.AzureDevOps == nil {
		return false, nil
	}
	// Copy before writing: the caller's AzureDevOps may be shared with an app
	// config, which must not carry the secret.
	azureDevOps := *trigger.AzureDevOps
	trigger.AzureDevOps = &azureDevOps

	previousSecret := ""
	if previous != nil && previous.AzureDevOps != nil {
		previousSecret = previous.AzureDevOps.WebhookSecret
	}
	azureDevOps.WebhookSecret = previousSecret
	if previousSecret != "" || !azureDevOps.Enabled {
		return false, nil
	}
	secret, err := generateWebhookTriggerSecret()
	if err != nil {
		return false, err
	}
	azureDevOps.WebhookSecret = secret
	return true, nil
}

// populateWebhookTriggerURL fills WebhookURL for webhook-driven triggers. The
// URL embeds the secret so it can be pasted into the upstream service as is.
func (s *HelixAPIServer) populateWebhookTriggerURL(triggerConfig *types.TriggerConfiguration) {
	if triggerConfig.Trigger.AzureDevOps == nil || !triggerConfig.Trigger.AzureDevOps.Enabled {
		return
	}
	baseURL := ""
	if s.Cfg != nil {
		baseURL = s.Cfg.WebServer.URL
	}
	webhookURL := fmt.Sprintf("%s/api/v1/webhooks/%s", baseURL, triggerConfig.ID)
	if secret := webhookTriggerSecret(triggerConfig); secret != "" {
		webhookURL += "?token=" + url.QueryEscape(secret)
	}
	triggerConfig.WebhookURL = webhookURL
}

// backfillWebhookTriggerSecret persists a secret on an enabled webhook trigger
// saved before secrets were required, so its owner can see a working URL.
func (s *HelixAPIServer) backfillWebhookTriggerSecret(ctx context.Context, triggerConfig *types.TriggerConfiguration) *types.TriggerConfiguration {
	current := triggerConfig.Trigger
	changed, err := ensureWebhookTriggerSecret(&triggerConfig.Trigger, &current)
	if err != nil || !changed {
		return triggerConfig
	}
	updated, err := s.Store.UpdateTriggerConfiguration(ctx, triggerConfig)
	if err != nil {
		log.Warn().Err(err).Str("trigger_config_id", triggerConfig.ID).Msg("failed to store webhook trigger secret")
		triggerConfig.Trigger.AzureDevOps.WebhookSecret = ""
		return triggerConfig
	}
	return updated
}

// backfillWebhookTriggerSecrets gives every enabled Azure DevOps trigger a
// webhook secret, so triggers saved before secrets were required (by the
// API or from an agent's config) get one without waiting for someone to
// list them. Run once at startup; failures are logged and retried by the
// per-request backfill.
func (s *HelixAPIServer) backfillWebhookTriggerSecrets(ctx context.Context) {
	triggers, err := s.Store.ListTriggerConfigurations(ctx, &store.ListTriggerConfigurationsQuery{})
	if err != nil {
		log.Warn().Err(err).Msg("failed to list triggers for webhook secret backfill")
		return
	}
	backfilled := 0
	for _, triggerConfig := range triggers {
		if triggerConfig.Trigger.AzureDevOps == nil || !triggerConfig.Trigger.AzureDevOps.Enabled ||
			triggerConfig.Trigger.AzureDevOps.WebhookSecret != "" {
			continue
		}
		if updated := s.backfillWebhookTriggerSecret(ctx, triggerConfig); webhookTriggerSecret(updated) != "" {
			backfilled++
		}
	}
	if backfilled > 0 {
		log.Info().Int("count", backfilled).Msg("generated webhook secrets for existing triggers")
	}
}
