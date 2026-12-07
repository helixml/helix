package server

import (
	"context"
	"errors"
	"testing"

	"github.com/helixml/helix/api/pkg/controller"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newForkProvisionAuthzTestServer(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	return &HelixAPIServer{
		Store:                 st,
		externalAgentExecutor: external_agent.NewMockExecutor(ctrl),
		Controller:            &controller.Controller{Options: controller.Options{Store: st}},
	}, st
}

func TestProvisionForkedTaskSessionFailsClosedWhenTaskLookupFails(t *testing.T) {
	srv, st := newForkProvisionAuthzTestServer(t)
	child := &types.Session{
		ID: "ses_child", Owner: "user-owner", ProjectID: "prj_stale",
		Metadata: types.SessionMetadata{SpecTaskID: "spt_missing"},
	}
	st.EXPECT().GetSpecTask(gomock.Any(), child.Metadata.SpecTaskID).Return(nil, errors.New("task lookup failed"))
	st.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	err := srv.provisionForkedSessionDesktop(context.Background(), &types.User{ID: "user-writer"}, child)
	require.ErrorContains(t, err, "task lookup failed")
}

func TestProvisionForkedTaskSessionChecksRuntimeOwnerNotAuthorizedActor(t *testing.T) {
	srv, st := newForkProvisionAuthzTestServer(t)
	actor := &types.User{ID: "user-writer"}
	owner := &types.User{ID: "user-revoked"}
	task := &types.SpecTask{ID: "spt_task", ProjectID: "prj_task", OrganizationID: "org_task"}
	project := &types.Project{ID: task.ProjectID, OrganizationID: task.OrganizationID, UserID: actor.ID}
	child := &types.Session{
		ID: "ses_child", Owner: owner.ID, ProjectID: task.ProjectID, OrganizationID: task.OrganizationID,
		Metadata: types.SessionMetadata{SpecTaskID: task.ID},
	}

	st.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
		OrganizationID: project.OrganizationID, UserID: actor.ID, Role: types.OrganizationRoleMember,
	}, nil)
	require.NoError(t, srv.authorizeUserToProjectForTaskExecution(context.Background(), actor, project.ID, types.ActionUpdate))

	st.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	st.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: owner.ID}).Return(owner, nil)
	st.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
		OrganizationID: project.OrganizationID, UserID: owner.ID, Role: types.OrganizationRoleMember,
	}, nil)
	st.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
	st.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)
	st.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	err := srv.provisionForkedSessionDesktop(context.Background(), actor, child)
	require.ErrorContains(t, err, "not authorized")
}
