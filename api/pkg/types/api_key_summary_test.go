package types

import (
	"database/sql"
	"strings"
	"testing"
)

func TestHashAPIKeySecretAndHelpers(t *testing.T) {
	secret := APIKeyPrefix + strings.Repeat("hash", 11)
	hashed := HashAPIKeySecret(secret)
	if !strings.HasPrefix(hashed, HashedAPIKeyPrefix) {
		t.Fatalf("hash %q lacks prefix", hashed)
	}
	if len(hashed) != len(HashedAPIKeyPrefix)+64 {
		t.Fatalf("hash length = %d, want %d", len(hashed), len(HashedAPIKeyPrefix)+64)
	}
	if !IsHashedAPIKey(hashed) {
		t.Fatal("IsHashedAPIKey rejected HashAPIKeySecret output")
	}
	if HashAPIKeySecret(hashed) != hashed {
		t.Fatal("HashAPIKeySecret is not idempotent")
	}
	if IsHashedAPIKey(secret) {
		t.Fatal("plaintext reported as hashed")
	}
	if IsHashedAPIKey(HashedAPIKeyPrefix + strings.Repeat("a", 63)) {
		t.Fatal("short hash reported as hashed")
	}
	if IsHashedAPIKey(HashedAPIKeyPrefix + strings.Repeat("Z", 64)) {
		t.Fatal("non-hex hash reported as hashed")
	}
	if HashAPIKeySecret(HashedAPIKeyPrefix+"not-a-digest") == HashedAPIKeyPrefix+"not-a-digest" {
		t.Fatal("non-digest sha256-prefixed string bypassed hashing")
	}
	if HashAPIKeySecret(secret) != HashAPIKeySecret(secret) {
		t.Fatal("hash is not deterministic")
	}
}

func TestAPIKeyIDStableAcrossHash(t *testing.T) {
	secret := APIKeyPrefix + strings.Repeat("stable", 8)
	hashed := HashAPIKeySecret(secret)
	if APIKeyID(secret) != APIKeyID(hashed) {
		t.Fatalf("IDs differ: plaintext %q, hashed %q", APIKeyID(secret), APIKeyID(hashed))
	}
	if !IsAPIKeyID(APIKeyID(secret)) {
		t.Fatalf("derived ID %q is not an API key ID", APIKeyID(secret))
	}
}

func TestSummaryNeverExposesHash(t *testing.T) {
	secret := APIKeyPrefix + strings.Repeat("summ", 11)
	hashed := HashAPIKeySecret(secret)

	plain := &ApiKey{Key: secret, Name: "app", Type: APIkeytypeApp}
	ps := plain.Summary()
	if strings.Contains(ps.KeyPrefix, HashedAPIKeyPrefix) || strings.Contains(ps.KeyPrefix, secret) {
		t.Fatalf("summary leaked secret: %q", ps.KeyPrefix)
	}
	if ps.KeyPrefix != APIKeyVisiblePrefix(secret) || ps.KeyPrefix != "hl-summ" {
		t.Fatalf("summary prefix = %q, want hl-summ", ps.KeyPrefix)
	}
	if ps.ID != APIKeyID(secret) {
		t.Fatalf("summary ID = %q, want %q", ps.ID, APIKeyID(secret))
	}

	// Even without a stored prefix a hash must never become KeyPrefix.
	hs := (&ApiKey{Key: hashed, Name: "app", Type: APIkeytypeApp}).Summary()
	if hs.KeyPrefix != "" {
		t.Fatalf("hashed summary KeyPrefix = %q, want empty", hs.KeyPrefix)
	}
	if hs.ID != ps.ID {
		t.Fatalf("hashed summary ID = %q, want %q", hs.ID, ps.ID)
	}
	if APIKeyVisiblePrefix(hashed) != "" {
		t.Fatal("hash usable as visible prefix")
	}

	storedPrefix := (&ApiKey{Key: hashed, KeyPrefix: "hl-summ", Type: APIkeytypeApp}).Summary()
	if storedPrefix.KeyPrefix != "hl-summ" {
		t.Fatalf("stored prefix not used: %q", storedPrefix.KeyPrefix)
	}
}

func TestAPIKeyVisiblePrefixShortSecret(t *testing.T) {
	if got := APIKeyVisiblePrefix("hl-short"); got != "" {
		t.Fatalf("short secret prefix = %q, want empty", got)
	}
	secret := APIKeyPrefix + strings.Repeat("x", 20)
	if got := APIKeyVisiblePrefix(secret); got != "hl-xxxx" {
		t.Fatalf("long secret prefix = %q, want hl-xxxx", got)
	}
}

func TestShouldHashAtRest(t *testing.T) {
	appID := &sql.NullString{String: "app_1", Valid: true}
	cases := map[string]struct {
		key  ApiKey
		want bool
	}{
		"app type":             {ApiKey{Type: APIkeytypeApp}, true},
		"app id on api":        {ApiKey{Type: APIkeytypeAPI, AppID: appID}, true},
		"org user-managed":          {ApiKey{Type: APIkeytypeAPI, OrganizationID: "org_1"}, true},
		"org user-managed default":  {ApiKey{Type: APIkeytypeNone, OrganizationID: "org_1"}, true},
		"project user-managed":      {ApiKey{Type: APIkeytypeAPI, ProjectID: "prj_1"}, true},
		"project user-managed none": {ApiKey{Type: APIkeytypeNone, ProjectID: "prj_1"}, true},
		"org session key":      {ApiKey{Type: APIkeytypeAPI, OrganizationID: "org_1", SessionID: "ses_1"}, false},
		"org spec task key":    {ApiKey{Type: APIkeytypeAPI, OrganizationID: "org_1", SpecTaskID: "spt_1"}, false},
		"project session key":  {ApiKey{Type: APIkeytypeAPI, ProjectID: "prj_1", SessionID: "ses_1"}, false},
		"personal":             {ApiKey{Type: APIkeytypeAPI}, false},
		"embed":                {ApiKey{Type: APIkeytypeEmbed}, false},
		"bot instance":         {ApiKey{Type: APIkeytypeBotInstance}, false},
		"session":              {ApiKey{Type: APIkeytypeAPI, SessionID: "ses_1"}, false},
		"spec task":            {ApiKey{Type: APIkeytypeAPI, SpecTaskID: "spt_1"}, false},
	}
	for name, tc := range cases {
		if got := tc.key.ShouldHashAtRest(); got != tc.want {
			t.Errorf("%s: ShouldHashAtRest = %v, want %v", name, got, tc.want)
		}
	}
}

func TestIsPersonal(t *testing.T) {
	appID := &sql.NullString{String: "app_1", Valid: true}
	if !(&ApiKey{Type: APIkeytypeAPI}).IsPersonal() {
		t.Fatal("unscoped api key should be personal")
	}
	if !(&ApiKey{Type: APIkeytypeNone}).IsPersonal() {
		t.Fatal("unscoped empty-type key should be personal")
	}
	for name, key := range map[string]*ApiKey{
		"app type": {Type: APIkeytypeApp},
		"app id":   {Type: APIkeytypeAPI, AppID: appID},
		"org":      {Type: APIkeytypeAPI, OrganizationID: "org_1"},
		"project":  {Type: APIkeytypeAPI, ProjectID: "prj_1"},
		"spec":     {Type: APIkeytypeAPI, SpecTaskID: "spt_1"},
		"session":  {Type: APIkeytypeAPI, SessionID: "ses_1"},
		"embed":         {Type: APIkeytypeEmbed},
		"bot":           {Type: APIkeytypeBotInstance},
		"task confined": {Type: APIkeytypeAPI, TaskConfined: true},
	} {
		if key.IsPersonal() {
			t.Errorf("%s: IsPersonal = true, want false", name)
		}
	}
}
