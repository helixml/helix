package model

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/helixml/helix/api/pkg/types"
)

//go:generate mockgen -source $GOFILE -destination model_info_mocks.go -package $GOPACKAGE

type ModelInfoProvider interface { //nolint:revive
	GetModelInfo(ctx context.Context, request *ModelInfoRequest) (*types.ModelInfo, error)
}

type ModelInfoRequest struct { //nolint:revive
	BaseURL  string
	Provider string
	Model    string
}

type BaseModelInfoProvider struct {
	catalog atomic.Pointer[modelCatalog]
}

type modelCatalog struct {
	providers map[string]map[string]*types.ModelInfo
	byURL     map[string]string
	unscoped  map[string]*types.ModelInfo
	aliases   map[string]*types.ModelInfo
}

func (p *BaseModelInfoProvider) GetModelInfo(_ context.Context, request *ModelInfoRequest) (*types.ModelInfo, error) {
	catalog := p.catalog.Load()
	provider := request.Provider
	if fromURL := catalog.byURL[normalizeProviderURL(request.BaseURL)]; fromURL != "" {
		provider = fromURL
	}

	index, known := catalog.providers[provider]
	if !known {
		index = catalog.unscoped
	}

	modelID := request.Model
	shortID := strings.TrimPrefix(modelID, "models/")
	info := index[modelID]
	if info == nil {
		info = index[modelLookupKey(shortID)]
	}
	if info == nil && provider == "anthropic" {
		info = catalog.aliases[anthropicAliasFamily(shortID)]
	}
	if info == nil {
		return nil, fmt.Errorf("model info not found for model %q (provider %q)", modelID, provider)
	}

	result := *info
	applyReasoningEffortProfile(&result, modelID)
	return &result, nil
}

func normalizeProviderURL(baseURL string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	baseURL = strings.TrimSuffix(baseURL, "/openai")
	return strings.TrimSuffix(baseURL, "/v1")
}

func modelLookupKey(id string) string {
	if _, modelID, ok := strings.Cut(id, "/"); ok {
		id = modelID
	}
	id = normalizeModelID(id)
	if strings.HasPrefix(id, "claude-") {
		id = trimAnthropicDateSuffix(strings.ReplaceAll(id, ".", "-"))
	}
	return id
}

// normalizeModelID recognizes Bedrock region/version IDs and Vertex date syntax.
func normalizeModelID(id string) string {
	s := strings.ToLower(id)
	regions := []string{"us", "eu", "apac", "global", "ap", "ca", "au", "jp", "in", "us-gov"}
	vendors := []string{"anthropic", "amazon", "cohere", "meta", "mistral", "ai21", "openai"}
	vendor, modelID, found := strings.Cut(s, ".")
	if found && slices.Contains(regions, vendor) {
		vendor, modelID, found = strings.Cut(modelID, ".")
	}
	if found && slices.Contains(vendors, vendor) {
		s = modelID
	}
	// Bedrock version suffix: "-v1:0" first (longest), then "-v1", then ":0".
	s = strings.TrimSuffix(s, "-v1:0")
	s = strings.TrimSuffix(s, "-v1")
	s = strings.TrimSuffix(s, ":0")
	// Vertex date syntax: replace "@YYYYMMDD" with "-YYYYMMDD".
	if i := strings.Index(s, "@"); i >= 0 {
		suf := s[i+1:]
		if len(suf) == 8 && allDigits(suf) {
			s = s[:i] + "-" + suf
		}
	}
	return s
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

var anthropicDateSuffixRe = regexp.MustCompile(`-\d{8}$`)
var anthropicFamilyVersionRe = regexp.MustCompile(`^claude-(opus|sonnet|haiku)-(\d+)(?:[-.](\d+))?(?:$|-)`)

func anthropicAliasFamily(model string) string {
	model = strings.ToLower(model)
	if model == "claude-subscription" {
		return "opus"
	}
	for _, family := range []string{"opus", "sonnet", "haiku"} {
		if model == family || strings.HasPrefix(model, family+"[") {
			return family
		}
	}
	return ""
}

func anthropicFamilyVersion(model string) (string, int, int, bool) {
	matches := anthropicFamilyVersionRe.FindStringSubmatch(strings.ToLower(model))
	if len(matches) == 0 || strings.Contains(model, "-fast") {
		return "", 0, 0, false
	}
	major, majorErr := strconv.Atoi(matches[2])
	minor := 0
	var minorErr error
	if matches[3] != "" {
		minor, minorErr = strconv.Atoi(matches[3])
	}
	return matches[1], major, minor, majorErr == nil && minorErr == nil
}

func trimAnthropicDateSuffix(slug string) string {
	return anthropicDateSuffixRe.ReplaceAllString(slug, "")
}
