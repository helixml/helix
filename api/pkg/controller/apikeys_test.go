package controller

import (
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"go.uber.org/mock/gomock"
)

func (suite *ControllerSuite) TestDeleteAPIKey_Owner() {
	user := &types.User{ID: "u1", Type: types.OwnerTypeUser}
	suite.store.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-old"}).
		Return(&types.ApiKey{Key: "hl-old", Owner: "u1", OwnerType: types.OwnerTypeUser}, nil)
	suite.store.EXPECT().DeleteAPIKey(gomock.Any(), "hl-old").Return(nil)

	suite.Require().NoError(suite.controller.DeleteAPIKey(suite.ctx, user, "hl-old"))
}

func (suite *ControllerSuite) TestDeleteAPIKey_OtherOwnerForbidden() {
	user := &types.User{ID: "u1", Type: types.OwnerTypeUser}
	suite.store.EXPECT().GetAPIKey(gomock.Any(), gomock.Any()).
		Return(&types.ApiKey{Key: "hl-x", Owner: "u2", OwnerType: types.OwnerTypeUser}, nil)

	err := suite.controller.DeleteAPIKey(suite.ctx, user, "hl-x")
	var httpErr *system.HTTPError
	suite.Require().ErrorAs(err, &httpErr)
	suite.Equal(403, httpErr.StatusCode)
}

func (suite *ControllerSuite) TestDeleteAPIKey_MissingKeyNotFound() {
	user := &types.User{ID: "u1", Type: types.OwnerTypeUser}
	suite.store.EXPECT().GetAPIKey(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)

	err := suite.controller.DeleteAPIKey(suite.ctx, user, "hl-missing")
	var httpErr *system.HTTPError
	suite.Require().ErrorAs(err, &httpErr)
	suite.Equal(404, httpErr.StatusCode)
}

func (suite *ControllerSuite) TestDeleteAPIKey_EmptyKeyBadRequest() {
	user := &types.User{ID: "u1", Type: types.OwnerTypeUser}

	err := suite.controller.DeleteAPIKey(suite.ctx, user, "")
	var httpErr *system.HTTPError
	suite.Require().ErrorAs(err, &httpErr)
	suite.Equal(400, httpErr.StatusCode)
}
