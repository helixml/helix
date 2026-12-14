package revdial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRevDialControlHandshakeReportsSandboxPlacement(t *testing.T) {
	trueValue := true
	falseValue := false
	for _, test := range []struct {
		name  string
		value *bool
		want  string
	}{
		{name: "disabled", value: &trueValue, want: "true"},
		{name: "enabled", value: &falseValue, want: "false"},
		{name: "omitted", value: nil, want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var gotAuthorization string
			var gotPlacement string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuthorization = r.Header.Get("Authorization")
				gotPlacement = r.Header.Get(SandboxPlacementDisabledHeader)
				http.Error(w, "stop after inspecting handshake", http.StatusForbidden)
			}))
			t.Cleanup(server.Close)

			client := NewClient(&ClientConfig{
				ServerURL:                server.URL,
				RunnerID:                 "hydra-runner-1",
				RunnerToken:              "runner-token",
				SandboxPlacementDisabled: test.value,
			})
			err := client.runConnection(context.Background())
			require.ErrorContains(t, err, "status 403")
			require.Equal(t, "Bearer runner-token", gotAuthorization)
			require.Equal(t, test.want, gotPlacement)
		})
	}
}
