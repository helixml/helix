package server

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/helixml/helix/api/pkg/connman"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

// A login desktop whose sandbox host was recycled can never be destroyed. Its
// session row must still go, or the stranded row blocks every later login.
func TestLoginCleanupDeletesSessionWhenHostIsGone(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := external_agent.NewMockExecutor(ctrl)
	server := &HelixAPIServer{Store: mockStore, externalAgentExecutor: executor}

	executor.EXPECT().DestroyDesktop(gomock.Any(), "ses_login", "").
		Return(fmt.Errorf("failed to dial Hydra via RevDial: %w", connman.ErrNoConnection))
	mockStore.EXPECT().DeleteSession(gomock.Any(), "ses_login").Return(&types.Session{ID: "ses_login"}, nil)

	require.NoError(t, server.cleanupSubscriptionLoginSession(context.Background(), "ses_login"))
}

// Any other teardown failure keeps the row, so a later login retries it.
func TestLoginCleanupKeepsSessionWhenDestroyFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := external_agent.NewMockExecutor(ctrl)
	server := &HelixAPIServer{Store: mockStore, externalAgentExecutor: executor}

	executor.EXPECT().DestroyDesktop(gomock.Any(), "ses_login", "").Return(errors.New("hydra returned 500"))
	mockStore.EXPECT().DeleteSession(gomock.Any(), gomock.Any()).Times(0)

	require.ErrorContains(t, server.cleanupSubscriptionLoginSession(context.Background(), "ses_login"), "destroy login desktop")
}
