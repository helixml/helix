package external_agent

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/gorm"
)

// recordingConnman answers every hydra request with 200 {} and records its
// method and path. Desktops are unreachable.
type recordingConnman struct {
	mu       sync.Mutex
	requests []string
}

func (c *recordingConnman) Dial(_ context.Context, deviceID string) (net.Conn, error) {
	if !strings.HasPrefix(deviceID, "hydra-") {
		return nil, errors.New("desktop unreachable")
	}
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		req, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			return
		}
		c.mu.Lock()
		c.requests = append(c.requests, req.Method+" "+req.URL.Path)
		c.mu.Unlock()
		_, _ = server.Write(httpResponse("200 OK", "application/json", `{}`))
	}()
	return client, nil
}

// After a create that finished late left an orphan holding the bot home, the
// bot's new session could never start. The latest start now wins: a deleted
// holder's container is destroyed, a live holder on the same runner is
// stopped (keeping its data), and the start is retried once.
func TestReleaseBotHome(t *testing.T) {
	inUse := &hydra.BotHomeInUseError{Key: "org_1/bot", HolderSessionID: "ses_old"}
	for _, tc := range []struct {
		name         string
		holder       *types.Session
		lookupErr    error
		createErr    error
		sandboxID    string
		wantRetry    bool
		wantErr      string
		wantRequests []string
		wantStopped  bool
	}{
		{name: "deleted holder is destroyed", holder: &types.Session{ID: "ses_old", SandboxID: "runner", DeletedAt: gorm.DeletedAt{Time: time.Now(), Valid: true}},
			createErr: inUse, wantRetry: true, wantRequests: []string{"POST /api/v1/dev-containers/ses_old/destroy"}},
		{name: "missing holder is destroyed", lookupErr: store.ErrNotFound, createErr: inUse, wantRetry: true,
			wantRequests: []string{"POST /api/v1/dev-containers/ses_old/destroy"}},
		{name: "live holder is stopped", holder: &types.Session{ID: "ses_old", SandboxID: "runner", Metadata: types.SessionMetadata{ExternalAgentStatus: "running"}},
			createErr: inUse, wantRetry: true, wantRequests: []string{"DELETE /api/v1/dev-containers/ses_old"}, wantStopped: true},
		{name: "live legacy local holder is stopped", holder: &types.Session{ID: "ses_old", Metadata: types.SessionMetadata{ExternalAgentStatus: "running"}},
			sandboxID: "local", createErr: inUse, wantRetry: true, wantRequests: []string{"DELETE /api/v1/dev-containers/ses_old"}, wantStopped: true},
		{name: "live legacy local holder is not touched from another runner", holder: &types.Session{ID: "ses_old"}, createErr: inUse,
			wantErr: `bot home is in use by session ses_old, which is recorded on runner "local", not "runner"; stop it first`},
		{name: "live holder on another runner is not touched", holder: &types.Session{ID: "ses_old", SandboxID: "other"}, createErr: inUse,
			wantErr: `bot home is in use by session ses_old, which is recorded on runner "other", not "runner"; stop it first`},
		{name: "lookup fails", lookupErr: errors.New("db down"), createErr: inUse,
			wantErr: "bot home is in use by session ses_old; looking it up failed: db down"},
		{name: "other error", createErr: errors.New("boom"), wantErr: "boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandboxID := tc.sandboxID
			if sandboxID == "" {
				sandboxID = "runner"
			}
			mockStore := store.NewMockStore(gomock.NewController(t))
			stored := tc.holder
			if errors.As(tc.createErr, new(*hydra.BotHomeInUseError)) {
				mockStore.EXPECT().GetSessionIncludingDeleted(gomock.Any(), "ses_old").Return(tc.holder, tc.lookupErr).MinTimes(1)
			}
			if tc.wantStopped {
				mockStore.EXPECT().ListAPIKeys(gomock.Any(), gomock.Any()).Return(nil, nil)
				mockStore.EXPECT().GetSession(gomock.Any(), "ses_old").DoAndReturn(func(context.Context, string) (*types.Session, error) {
					copy := *stored
					return &copy, nil
				})
				mockStore.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, s types.Session) (*types.Session, error) {
					stored = &s
					return &s, nil
				})
			}
			connman := &recordingConnman{}
			h := newTestExecutor(mockStore)
			h.connman = connman
			h.workspaceBasePathForCloning = t.TempDir()

			retry, err := h.releaseBotHome(context.Background(), hydra.NewRevDialClient(connman, "hydra-"+sandboxID), sandboxID, "ses_new", tc.createErr)

			require.Equal(t, tc.wantRetry, retry)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantErr)
			}
			require.Equal(t, tc.wantRequests, connman.requests)
			if tc.wantStopped {
				require.Equal(t, "stopped", stored.Metadata.ExternalAgentStatus, "the stopped holder must show as stopped")
			}
		})
	}
}
