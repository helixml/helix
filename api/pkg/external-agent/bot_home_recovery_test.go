package external_agent

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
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
// method and path.
type recordingConnman struct {
	mu       sync.Mutex
	requests []string
}

func (c *recordingConnman) Dial(context.Context, string) (net.Conn, error) {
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
// bot's new session could never start. StartDesktop now frees the home when
// its holder is a deleted session, and never touches a live holder.
func TestReleaseBotHomeFromDeadHolder(t *testing.T) {
	inUse := &hydra.BotHomeInUseError{Key: "org_1/bot", HolderSessionID: "ses_old"}
	for _, tc := range []struct {
		name        string
		holder      *types.Session
		lookupErr   error
		createErr   error
		wantRetry   bool
		wantErr     string
		wantDestroy bool
	}{
		{name: "deleted holder", holder: &types.Session{ID: "ses_old", DeletedAt: gorm.DeletedAt{Time: time.Now(), Valid: true}},
			createErr: inUse, wantRetry: true, wantDestroy: true},
		{name: "holder row gone", lookupErr: store.ErrNotFound, createErr: inUse, wantRetry: true, wantDestroy: true},
		{name: "live holder", holder: &types.Session{ID: "ses_old"}, createErr: inUse,
			wantErr: "bot home is in use by session ses_old, which is still live; stop it first"},
		{name: "lookup fails", lookupErr: errors.New("db down"), createErr: inUse,
			wantErr: "bot home is in use by session ses_old; checking whether it is alive failed: db down"},
		{name: "other error", createErr: errors.New("boom"), wantErr: "boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockStore := store.NewMockStore(gomock.NewController(t))
			if errors.As(tc.createErr, new(*hydra.BotHomeInUseError)) {
				mockStore.EXPECT().GetSessionIncludingDeleted(gomock.Any(), "ses_old").Return(tc.holder, tc.lookupErr)
			}
			connman := &recordingConnman{}
			h := newTestExecutor(mockStore)
			h.connman = connman

			retry, err := h.releaseBotHomeFromDeadHolder(context.Background(), hydra.NewRevDialClient(connman, "hydra-runner"), "ses_new", tc.createErr)

			require.Equal(t, tc.wantRetry, retry)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantErr)
			}
			if tc.wantDestroy {
				require.Equal(t, []string{"POST /api/v1/dev-containers/ses_old/destroy"}, connman.requests)
			} else {
				require.Empty(t, connman.requests, "a live or unknown holder must not be touched")
			}
		})
	}
}
