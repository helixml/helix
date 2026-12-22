package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/data"
	"github.com/helixml/helix/api/pkg/filestore"
	"github.com/helixml/helix/api/pkg/license"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	jsoniter "github.com/json-iterator/go"
	"github.com/rs/zerolog/log"
)

// publicServerURL returns the operator-configured public origin to
// surface to the frontend. Returns empty string when the config
// value is missing or points at localhost — both cases signal "the
// frontend can't trust this; use window.location.origin instead and
// warn the user if that's also unreachable". Trims trailing slashes
// so callers can concatenate without doubling up.
func publicServerURL(raw string) string {
	raw = strings.TrimSpace(strings.TrimRight(raw, "/"))
	if raw == "" {
		return ""
	}
	low := strings.ToLower(raw)
	if strings.Contains(low, "://localhost") || strings.Contains(low, "://127.0.0.1") || strings.Contains(low, "://0.0.0.0") {
		return ""
	}
	return raw
}

// getConfig godoc
// @Summary Get config
// @Description Get config
// @Tags    config
// @Success 200 {object} types.ServerConfigForFrontend
// @Router /api/v1/config [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getConfig(ctx context.Context) (types.ServerConfigForFrontend, error) {
	filestorePrefix := ""

	if apiServer.Cfg.FileStore.LocalFSPath != "" {
		filestorePrefix = fmt.Sprintf("%s%s/filestore/viewer", apiServer.Cfg.WebServer.URL, APIPrefix)
	} else {
		return types.ServerConfigForFrontend{}, system.NewHTTPError500("we currently only support local filestore")
	}

	currentVersion := data.GetHelixVersion()
	latestVersion := ""
	deploymentID := "unknown"
	if apiServer.pingService != nil {
		latestVersion = apiServer.pingService.GetLatestVersion()
		deploymentID = apiServer.pingService.GetDeploymentID()
		// If we cannot decode the license, signal that to the frontend via
		// deployment_id="unknown" (same wire contract as before). The full
		// license payload now lives behind auth on /status.
		if decoded, err := apiServer.pingService.GetLicenseInfo(ctx); err != nil || decoded == nil {
			log.Warn().
				Err(err).
				Bool("license_nil", decoded == nil).
				Msg("license check failed - setting deployment_id to unknown")
			deploymentID = "unknown"
		}
	}

	config := types.ServerConfigForFrontend{
		CodeAgentModels:                        types.CodeAgentModels,
		RegistrationEnabled:                    apiServer.Cfg.Auth.RegistrationEnabled && apiServer.passwordAuthEnabled(),
		RequireActiveSubscription:              apiServer.Cfg.Stripe.RequireActiveSubscription,
		AuthProvider:                           apiServer.Cfg.Auth.Provider,
		FilestorePrefix:                        filestorePrefix,
		StripeEnabled:                          apiServer.Stripe.Enabled(),
		BillingEnabled:                         apiServer.Cfg.Stripe.BillingEnabled,
		MinimumInferenceBalance:                apiServer.Cfg.Stripe.MinimumInferenceBalance,
		GoogleAnalyticsFrontend:                apiServer.Cfg.Janitor.GoogleAnalyticsFrontend,
		ToolsEnabled:                           apiServer.Cfg.Tools.Enabled,
		AppsEnabled:                            apiServer.Cfg.Apps.Enabled,
		DisableLLMCallLogging:                  apiServer.Cfg.DisableLLMCallLogging,
		Version:                                currentVersion,
		LatestVersion:                          latestVersion,
		DeploymentID:                           deploymentID,
		OrganizationsCreateEnabledForNonAdmins: apiServer.Cfg.Organizations.CreateEnabledForNonAdmins,
		Edition:                                apiServer.Cfg.Edition,
		DefaultSpecTaskSandbox:                 *types.DefaultSpecTaskSandboxResources(),
		NativeDisplay:                          types.GetNativeDisplay(),
		DefaultChatSystemPrompt:                types.DefaultChatSystemPrompt,
		DevSubdomain:                           apiServer.Cfg.WebServer.DevSubdomain,
		PreviewURLHTTPS:                        apiServer.Cfg.WebServer.PreviewURLHTTPS,
		// ServerURL: operator-configured public origin. Empty when
		// only the default localhost listen-URL is set, which signals
		// the frontend to surface its window.location.origin instead
		// (and to warn the user if that ends up being a localhost
		// URL that GitHub can't reach).
		ServerURL: publicServerURL(apiServer.Cfg.WebServer.URL),
	}

	systemSettings, err := apiServer.Store.GetSystemSettings(ctx)
	if err != nil {
		return types.ServerConfigForFrontend{}, system.NewHTTPError500(err.Error())
	}
	config.ProvidersManagementEnabled = providersManagementEnabled(systemSettings, apiServer.Cfg)
	config.OnboardingHelixModelProvider = systemSettings.OnboardingHelixModelProvider
	config.OnboardingHelixModel = systemSettings.OnboardingHelixModel
	config.OnboardingHelixModelEffort = systemSettings.OnboardingHelixModelEffort

	// /config is unauthenticated (registered on insecureRouter), so we don't
	// know which user is calling and can't ask the quota manager for their
	// resolved cap. Return the Free-tier env value as the floor. Real
	// enforcement still happens server-side in StartDesktop via the quota
	// manager, which picks the correct Free or Pro tier per wallet. -1 in
	// the env means unlimited.
	config.MaxConcurrentDesktops = apiServer.Cfg.SubscriptionQuotas.Projects.Free.MaxConcurrentDesktops

	// Check if any global AI providers are configured on this deployment
	globalProviders, err := apiServer.Store.ListProviderEndpoints(ctx, &store.ListProviderEndpointsQuery{
		Owner:      string(types.OwnerTypeSystem),
		WithGlobal: true,
	})
	if err != nil {
		log.Warn().Err(err).Msg("failed to check for global providers")
	} else {
		config.HasProviders = len(globalProviders) > 0
	}

	return config, nil
}

func (apiServer *HelixAPIServer) config(_ http.ResponseWriter, req *http.Request) (types.ServerConfigForFrontend, error) {
	config, err := apiServer.getConfig(req.Context())
	if err != nil {
		return config, err
	}
	// The exact build and the deployment's identity are for signed-in users
	// (update banner, licence gate, support debug context); an anonymous
	// caller only needs what renders the login and registration pages.
	if !hasUser(getRequestUser(req)) {
		config.Version = ""
		config.LatestVersion = ""
		config.DeploymentID = ""
	}
	return config, nil
}

// status godoc
// @Summary Get user status
// @Description Per-user status: credits, admin flag, slug, user config, plus the
// @Description licence payload (moved here from /api/v1/config so it is not
// @Description disclosed unauthenticated).
// @Tags    config
// @Success 200 {object} types.UserStatus
// @Router /api/v1/status [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) status(_ http.ResponseWriter, req *http.Request) (types.UserStatus, error) {
	user := getRequestUser(req)
	ctx := req.Context()

	status, err := apiServer.Controller.GetStatus(ctx, user)
	if err != nil {
		return status, err
	}

	// License info moved here from /config so it is not disclosed
	// unauthenticated.
	if apiServer.pingService != nil {
		if decoded, err := apiServer.pingService.GetLicenseInfo(ctx); err == nil && decoded != nil {
			status.License = frontendLicenseInfo(decoded, isAdmin(user))
		}
	}

	return status, nil
}

// filestoreConfig godoc
// @Summary Get filestore configuration
// @Description Get the filestore configuration including user prefix and available folders
// @Tags    filestore
// @Accept  json
// @Produce json
// @Success 200 {object} filestore.Config
// @Router /api/v1/filestore/config [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) filestoreConfig(_ http.ResponseWriter, req *http.Request) (filestore.Config, error) {
	return apiServer.Controller.FilestoreConfig(getOwnerContext(req))
}

// filestoreList godoc
// @Summary List filestore items
// @Description List files and folders in the specified path. Supports both user and app-scoped paths
// @Tags    filestore
// @Accept  json
// @Produce json
// @Param   path query string false "Path to list (e.g., 'documents', 'apps/app_id/folder')"
// @Success 200 {array} filestore.Item
// @Router /api/v1/filestore/list [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) filestoreList(_ http.ResponseWriter, req *http.Request) ([]filestore.Item, error) {
	path := req.URL.Query().Get("path")

	// Only admins can list the root apps directory to prevent app enumeration
	if path == "apps" {
		isAdmin := apiServer.isAdmin(req)
		if !isAdmin {
			return nil, system.NewHTTPError403("access denied: only administrators can list all apps")
		}
	}

	// Check if this is an app-scoped path
	if controller.IsAppPath(path) {
		appID, err := controller.ExtractAppID(path)
		if err != nil {
			return nil, system.NewHTTPError400("invalid app path format")
		}

		// Check app filestore access for app-scoped paths
		hasAccess, _, err := apiServer.checkAppFilestoreAccess(req.Context(), path, req, types.ActionList)
		if err != nil {
			return nil, err
		}
		if !hasAccess {
			return nil, system.NewHTTPError403("access denied to app filestore path: " + path)
		}

		// Extract the relative path within the app
		relativePath := path[len("apps/")+len(appID):]
		relativePath = strings.TrimPrefix(relativePath, "/")

		// Use the app-specific list method
		return apiServer.Controller.FilestoreAppList(appID, relativePath)
	}

	// Regular user path handling
	if err := keyFilestorePathRefusal(req, path); err != nil {
		return nil, err
	}
	return apiServer.Controller.FilestoreList(getOwnerContext(req), path)
}

// filestoreGet godoc
// @Summary Get filestore item
// @Description Get information about a specific file or folder in the filestore
// @Tags    filestore
// @Accept  json
// @Produce json
// @Param   path query string true "Path to the file or folder (e.g., 'documents/file.pdf', 'apps/app_id/folder')"
// @Success 200 {object} filestore.Item
// @Router /api/v1/filestore/get [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) filestoreGet(_ http.ResponseWriter, req *http.Request) (filestore.Item, error) {
	path := req.URL.Query().Get("path")

	// Check if this is an app-scoped path
	if controller.IsAppPath(path) {
		appID, err := controller.ExtractAppID(path)
		if err != nil {
			return filestore.Item{}, system.NewHTTPError400("invalid app path format")
		}

		// Check app filestore access for app-scoped paths
		hasAccess, _, err := apiServer.checkAppFilestoreAccess(req.Context(), path, req, types.ActionGet)
		if err != nil {
			return filestore.Item{}, err
		}
		if !hasAccess {
			return filestore.Item{}, system.NewHTTPError403("access denied to app filestore path: " + path)
		}

		// Extract the relative path within the app
		relativePath := path[len("apps/")+len(appID):]
		relativePath = strings.TrimPrefix(relativePath, "/")

		// Use the app-specific get method
		return apiServer.Controller.FilestoreAppGet(appID, relativePath)
	}

	// Regular user path handling
	if err := keyFilestorePathRefusal(req, path); err != nil {
		return filestore.Item{}, err
	}
	return apiServer.Controller.FilestoreGet(getOwnerContext(req), path)
}

// filestoreCreateFolder godoc
// @Summary Create filestore folder
// @Description Create a new folder in the filestore at the specified path
// @Tags    filestore
// @Accept  json
// @Produce json
// @Param   request body object{path=string} true "Request body with folder path"
// @Success 200 {object} filestore.Item
// @Router /api/v1/filestore/folder [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) filestoreCreateFolder(_ http.ResponseWriter, req *http.Request) (filestore.Item, error) {
	var request struct {
		Path string `json:"path"`
	}
	if err := jsoniter.NewDecoder(req.Body).Decode(&request); err != nil {
		return filestore.Item{}, jsonDecodeHTTPError(err)
	}

	// Check if this is an app-scoped path
	if controller.IsAppPath(request.Path) {
		appID, err := controller.ExtractAppID(request.Path)
		if err != nil {
			return filestore.Item{}, system.NewHTTPError400("invalid app path format")
		}

		// Check app filestore access for app-scoped paths
		hasAccess, _, err := apiServer.checkAppFilestoreAccess(req.Context(), request.Path, req, types.ActionCreate)
		if err != nil {
			return filestore.Item{}, err
		}
		if !hasAccess {
			return filestore.Item{}, system.NewHTTPError403("access denied to app filestore path: " + request.Path)
		}

		// Extract the relative path within the app
		relativePath := request.Path[len("apps/")+len(appID):]
		relativePath = strings.TrimPrefix(relativePath, "/")

		// Use the app-specific create folder method
		return apiServer.Controller.FilestoreAppCreateFolder(appID, relativePath)
	}

	// Regular user path handling
	if err := keyFilestorePathRefusal(req, request.Path); err != nil {
		return filestore.Item{}, err
	}
	return apiServer.Controller.FilestoreCreateFolder(getOwnerContext(req), request.Path)
}

// filestoreRename godoc
// @Summary Rename filestore item
// @Description Rename a file or folder in the filestore. Cannot rename between different scopes (user/app)
// @Tags    filestore
// @Accept  json
// @Produce json
// @Param   path query string true "Current path of the file or folder"
// @Param   new_path query string true "New path for the file or folder"
// @Success 200 {object} filestore.Item
// @Router /api/v1/filestore/rename [put]
// @Security BearerAuth
func (apiServer *HelixAPIServer) filestoreRename(_ http.ResponseWriter, req *http.Request) (filestore.Item, error) {
	path := req.URL.Query().Get("path")
	newPath := req.URL.Query().Get("new_path")

	// Prevent cross-scope renaming
	// Check if paths are in different scopes (user vs app or different apps)
	fromAppPath := controller.IsAppPath(path)
	toAppPath := controller.IsAppPath(newPath)

	// Don't allow moving between user space and app space
	if fromAppPath != toAppPath {
		return filestore.Item{}, system.NewHTTPError400("cannot rename files between different scopes (user/app)")
	}

	// For app paths, ensure it's the same app
	if fromAppPath && toAppPath {
		fromAppID, err := controller.ExtractAppID(path)
		if err != nil {
			return filestore.Item{}, system.NewHTTPError400("invalid source app path")
		}

		toAppID, err := controller.ExtractAppID(newPath)
		if err != nil {
			return filestore.Item{}, system.NewHTTPError400("invalid destination app path")
		}

		if fromAppID != toAppID {
			return filestore.Item{}, system.NewHTTPError400("cannot rename files between different apps")
		}
	}

	// Check app filestore access for app-scoped paths
	if fromAppPath {
		hasAccess, _, err := apiServer.checkAppFilestoreAccess(req.Context(), path, req, types.ActionUpdate)
		if err != nil {
			return filestore.Item{}, err
		}
		if !hasAccess {
			return filestore.Item{}, system.NewHTTPError403("access denied to app filestore path: " + path)
		}
	}

	// Return to the controller which handles path sanitization for user context
	if !fromAppPath {
		if err := keyFilestorePathRefusal(req, path, newPath); err != nil {
			return filestore.Item{}, err
		}
	}
	return apiServer.Controller.FilestoreRename(getOwnerContext(req), path, newPath)
}

// filestoreDelete godoc
// @Summary Delete filestore item
// @Description Delete a file or folder from the filestore
// @Tags    filestore
// @Accept  json
// @Produce json
// @Param   path query string true "Path to the file or folder to delete"
// @Success 200 {object} object{path=string} "Path of the deleted item"
// @Router /api/v1/filestore/delete [delete]
// @Security BearerAuth
func (apiServer *HelixAPIServer) filestoreDelete(_ http.ResponseWriter, req *http.Request) (string, error) {
	path := req.URL.Query().Get("path")

	// Check if this is an app-scoped path
	if controller.IsAppPath(path) {
		appID, err := controller.ExtractAppID(path)
		if err != nil {
			return "", system.NewHTTPError400("invalid app path format")
		}

		// Check app filestore access for app-scoped paths
		hasAccess, _, err := apiServer.checkAppFilestoreAccess(req.Context(), path, req, types.ActionDelete)
		if err != nil {
			return "", err
		}
		if !hasAccess {
			return "", system.NewHTTPError403("access denied to app filestore path: " + path)
		}

		// Extract the relative path within the app
		relativePath := path[len("apps/")+len(appID):]
		relativePath = strings.TrimPrefix(relativePath, "/")

		// Use the app-specific delete method
		err = apiServer.Controller.FilestoreAppDelete(appID, relativePath)
		return path, err
	}

	// Regular user path handling
	if err := keyFilestorePathRefusal(req, path); err != nil {
		return "", err
	}
	err := apiServer.Controller.FilestoreDelete(getOwnerContext(req), path)
	return path, err
}

// filestoreUpload godoc
// @Summary Upload files to filestore
// @Description Upload one or more files to the filestore. The path may be a directory, in which case multipart filenames are appended, or the exact full path when its basename matches the multipart filename.
// @Tags    filestore
// @Accept  multipart/form-data
// @Produce json
// @Param   path query string true "Destination directory or exact full file path (e.g., 'documents' or 'documents/report.json')"
// @Param   files formData file true "Files to upload (multipart form data)"
// @Success 200 {object} object{success=bool} "Upload success status"
// @Router /api/v1/filestore/upload [post]
// @Security BearerAuth
// TODO version of this which is session specific
func (apiServer *HelixAPIServer) filestoreUpload(_ http.ResponseWriter, req *http.Request) (bool, error) {
	path := req.URL.Query().Get("path")

	// Check if this is an app-scoped path
	if controller.IsAppPath(path) {
		appID, err := controller.ExtractAppID(path)
		if err != nil {
			log.Error().Err(err).Str("path", path).Msg("invalid app path format")
			return false, system.NewHTTPError400("invalid app path format")
		}

		// Check app filestore access for app-scoped paths
		hasAccess, _, err := apiServer.checkAppFilestoreAccess(req.Context(), path, req, types.ActionCreate)
		if err != nil {
			log.Error().Err(err).Str("path", path).Msg("error checking app filestore access")
			return false, err
		}
		if !hasAccess {
			log.Error().Str("path", path).Msg("access denied to app filestore path")
			return false, system.NewHTTPError403("access denied to app filestore path: " + path)
		}

		// Parse and handle file upload
		err = req.ParseMultipartForm(10 << 20)
		if err != nil {
			return false, system.NewHTTPError400("invalid multipart upload")
		}

		if len(req.MultipartForm.File["files"]) == 0 {
			return false, system.NewHTTPError400("no files to upload")
		}

		files := req.MultipartForm.File["files"]
		for _, fileHeader := range files {
			file, err := fileHeader.Open()
			if err != nil {
				return false, system.NewHTTPError400("unable to open uploaded file")
			}
			defer file.Close()

			destination, err := filestoreAppUploadDestination(path, appID, fileHeader.Filename)
			if err != nil {
				return false, system.NewHTTPError400("invalid upload path: " + err.Error())
			}

			// Use the app-specific upload method
			_, err = apiServer.Controller.FilestoreAppUploadFile(appID, destination, file)
			if err != nil {
				return false, fmt.Errorf("unable to upload file: %w", err)
			}
		}

		return true, nil
	}

	// Regular user path handling
	err := req.ParseMultipartForm(10 << 20)
	if err != nil {
		return false, system.NewHTTPError400("invalid multipart upload")
	}

	if len(req.MultipartForm.File["files"]) == 0 {
		return false, system.NewHTTPError400("no files to upload")
	}

	files := req.MultipartForm.File["files"]
	for _, fileHeader := range files {
		file, err := fileHeader.Open()
		if err != nil {
			return false, system.NewHTTPError400("unable to open uploaded file")
		}
		defer file.Close()

		destination, err := filestoreUploadDestination(path, fileHeader.Filename)
		if err != nil {
			return false, system.NewHTTPError400("invalid upload path: " + err.Error())
		}
		if err := keyFilestorePathRefusal(req, destination); err != nil {
			return false, err
		}

		_, err = apiServer.Controller.FilestoreUploadFile(getOwnerContext(req), destination, file)
		if err != nil {
			return false, fmt.Errorf("unable to upload file: %w", err)
		}
	}

	return true, nil
}

func filestoreUploadDestination(requestPath, uploadedFilename string) (string, error) {
	if uploadedFilename == "" {
		return "", fmt.Errorf("uploaded filename is required")
	}
	filename := pathpkg.Base(strings.ReplaceAll(uploadedFilename, `\`, "/"))
	if filename == "." || filename == ".." || filename == "/" {
		return "", fmt.Errorf("invalid uploaded filename: %s", uploadedFilename)
	}
	cleanPath, err := filestore.CleanRelativePath(requestPath)
	if err != nil {
		return "", err
	}
	if requestPath == "" || cleanPath == "." {
		return filename, nil
	}
	if strings.HasSuffix(requestPath, "/") {
		return filepath.Join(cleanPath, filename), nil
	}
	if filepath.Base(cleanPath) == filename {
		return cleanPath, nil
	}
	return filepath.Join(cleanPath, filename), nil
}

func filestoreAppUploadDestination(requestPath, appID, uploadedFilename string) (string, error) {
	appPrefix := pathpkg.Join("apps", appID)
	if requestPath != appPrefix && !strings.HasPrefix(requestPath, appPrefix+"/") {
		return "", fmt.Errorf("path is outside app scope: %s", requestPath)
	}
	relativePath := strings.TrimPrefix(requestPath, appPrefix)
	relativePath = strings.TrimPrefix(relativePath, "/")
	return filestoreUploadDestination(relativePath, uploadedFilename)
}

func (apiServer *HelixAPIServer) isAdmin(req *http.Request) bool {
	user := getRequestUser(req)
	if user.ID == "" {
		return false
	}
	return apiServer.authMiddleware.isAdminWithContext(req.Context(), user.ID)
}

// Sandbox-absorbs-runner pivot: the legacy /api/v1/dashboard endpoint is
// gone. The admin UI now reads SandboxInstance + RunnerProfile + the
// inference router's available-models list directly via their own routes.

// usersList godoc
// @Summary List users with pagination and filtering
// @Description List users with pagination support and optional filtering by email domain or username. Supports ILIKE matching for email domains (e.g., "hotmail.com" will find all users with @hotmail.com emails) and partial username matching. Pass `query` to match across email, username, and full_name in one go.
// @Tags    users
// @Accept  json
// @Produce json
// @Param page query int false "Page number (default: 1)"
// @Param per_page query int false "Number of users per page (max: 200, default: 50)"
// @Param query query string false "Free-text search across email, username, and full_name (ILIKE)"
// @Param email query string false "Filter by email domain (e.g., 'hotmail.com') or exact email"
// @Param username query string false "Filter by username (partial match)"
// @Param admin query bool false "Filter by admin status"
// @Param type query string false "Filter by user type"
// @Param token_type query string false "Filter by token type"
// @Success 200 {object} types.PaginatedUsersList
// @Router /api/v1/users [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) usersList(_ http.ResponseWriter, req *http.Request) (*types.PaginatedUsersList, error) {
	ctx := req.Context()
	user := getRequestUser(req)

	// Only admins can list users
	if !user.Admin {
		return nil, system.NewHTTPError403("only admins can list users")
	}

	// Parse query parameters
	page := 1
	if p := req.URL.Query().Get("page"); p != "" {
		if parsedPage, err := strconv.Atoi(p); err == nil && parsedPage > 0 {
			page = parsedPage
		}
	}

	perPage := 50
	if pp := req.URL.Query().Get("per_page"); pp != "" {
		if parsedPerPage, err := strconv.Atoi(pp); err == nil && parsedPerPage > 0 {
			perPage = parsedPerPage
		}
	}

	// Build query
	query := &store.ListUsersQuery{
		Page:    page,
		PerPage: perPage,
		Order:   "created_at DESC",
	}

	// Add filters
	if q := req.URL.Query().Get("query"); q != "" {
		query.Query = q
	}
	if email := req.URL.Query().Get("email"); email != "" {
		query.Email = email
	}
	if username := req.URL.Query().Get("username"); username != "" {
		query.Username = username
	}
	if admin := req.URL.Query().Get("admin"); admin != "" {
		if adminBool, err := strconv.ParseBool(admin); err == nil {
			query.Admin = adminBool
		}
	}
	if userType := req.URL.Query().Get("type"); userType != "" {
		query.Type = types.OwnerType(userType)
	}
	if tokenType := req.URL.Query().Get("token_type"); tokenType != "" {
		query.TokenType = types.TokenType(tokenType)
	}
	if w := req.URL.Query().Get("waitlisted"); w != "" {
		if b, err := strconv.ParseBool(w); err == nil {
			query.Waitlisted = &b
		}
	}

	// Get users from store
	users, totalCount, err := apiServer.Store.ListUsers(ctx, query)
	if err != nil {
		return nil, err
	}

	// Apply ADMIN_USER_IDS logic to compute effective admin status
	// This ensures the list reflects both database admin field and env var overrides
	adminUserIDs := apiServer.Cfg.WebServer.AdminUserIDs
	for i := range users {
		// Check if user is in ADMIN_USER_IDS list
		for _, adminID := range adminUserIDs {
			if adminID == config.AdminAllUsers {
				users[i].Admin = true
				break
			}
			if adminID == users[i].ID {
				users[i].Admin = true
				break
			}
		}
	}

	if includes := req.URL.Query().Get("include"); strings.Contains(includes, "trial") {
		for _, u := range users {
			apiServer.enrichUserTrialDisplay(ctx, u)
		}
	}

	// Calculate total pages
	totalPages := int((totalCount + int64(perPage) - 1) / int64(perPage))

	// Create response
	response := &types.PaginatedUsersList{
		Users:      users,
		Page:       page,
		PageSize:   perPage,
		TotalCount: totalCount,
		TotalPages: totalPages,
	}

	return response, nil
}

// createUser godoc
// @Summary Create a new user (Admin only)
// @Description Create a new user with the specified details. Only admins can create users.
// @Tags    users
// @Accept  json
// @Produce json
// @Param request body types.AdminCreateUserRequest true "User creation request"
// @Success 200 {object} types.User
// @Router /api/v1/users [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) createUser(_ http.ResponseWriter, req *http.Request) (*types.User, error) {
	ctx := req.Context()
	user := getRequestUser(req)

	if !user.Admin {
		return nil, system.NewHTTPError403("only admins can create users")
	}

	if !apiServer.passwordAuthEnabled() {
		return nil, system.NewHTTPError400(
			"User creation is managed by your OIDC provider. " +
				"Create the user in the OIDC provider's admin console; " +
				"they will be provisioned in Helix on first login.")
	}

	var request types.AdminCreateUserRequest

	if err := jsoniter.NewDecoder(req.Body).Decode(&request); err != nil {
		return nil, jsonDecodeHTTPError(err)
	}

	if request.Email == "" {
		return nil, system.NewHTTPError400("email is required")
	}

	if request.Password == "" {
		return nil, system.NewHTTPError400("password is required")
	}

	existingUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{
		Email: request.Email,
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, system.NewHTTPError500("failed to check if user exists: " + err.Error())
	}
	if existingUser != nil {
		return nil, system.NewHTTPError400("email is already taken")
	}

	userID := system.GenerateUserID()
	newUser := &types.User{
		ID:       userID,
		Email:    request.Email,
		FullName: request.FullName,
		Username: request.Email,
		Password: request.Password,
		Admin:    request.Admin,
		// An admin creating the account vouches for the address.
		EmailVerified: true,
		Type:          types.OwnerTypeUser,
		AuthProvider:  types.AuthProviderRegular,
		CreatedAt:     time.Now(),
	}

	createdUser, err := apiServer.authenticator.CreateUser(ctx, newUser)
	if err != nil {
		return nil, system.NewHTTPError500("failed to create user: " + err.Error())
	}

	return createdUser, nil
}

// adminResetPassword godoc
// @Summary Reset a user's password (Admin only)
// @Description Reset the password for any user. Only admins can use this endpoint.
// @Tags    users
// @Accept  json
// @Produce json
// @Param id path string true "User ID"
// @Param request body types.AdminResetPasswordRequest true "New password"
// @Success 200 {object} types.User
// @Failure 400 {object} system.HTTPError "Invalid request"
// @Failure 403 {object} system.HTTPError "Not authorized"
// @Failure 404 {object} system.HTTPError "User not found"
// @Router /api/v1/admin/users/{id}/password [put]
// @Security BearerAuth
func (apiServer *HelixAPIServer) adminResetPassword(_ http.ResponseWriter, req *http.Request) (*types.User, error) {
	ctx := req.Context()
	adminUser := getRequestUser(req)

	if !adminUser.Admin {
		return nil, system.NewHTTPError403("only admins can reset user passwords")
	}

	if !apiServer.passwordAuthEnabled() {
		return nil, system.NewHTTPError400(
			"Passwords are managed by your OIDC provider; Helix passwords cannot be set.")
	}

	targetUserID := mux.Vars(req)["id"]
	if targetUserID == "" {
		return nil, system.NewHTTPError400("user ID is required")
	}

	var request types.AdminResetPasswordRequest
	if err := jsoniter.NewDecoder(req.Body).Decode(&request); err != nil {
		return nil, jsonDecodeHTTPError(err)
	}

	if request.NewPassword == "" {
		return nil, system.NewHTTPError400("new password is required")
	}

	// Verify the target user exists
	targetUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: targetUserID})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("user not found")
		}
		return nil, system.NewHTTPError500("failed to get user: " + err.Error())
	}

	// Update the password using the authenticator
	err = apiServer.authenticator.UpdatePassword(ctx, targetUserID, request.NewPassword)
	if err != nil {
		return nil, system.NewHTTPError400("failed to update password: " + err.Error())
	}

	// An admin resets a password to lock out whoever held the old one; the
	// user's existing sessions go with it.
	if apiServer.sessionManager != nil {
		if err := apiServer.sessionManager.RevokeUserSessions(ctx, targetUserID, ""); err != nil {
			return nil, system.NewHTTPError500("password updated but failed to revoke the user's sessions: " + err.Error())
		}
	}

	log.Info().
		Str("admin_id", adminUser.ID).
		Str("admin_email", adminUser.Email).
		Str("target_user_id", targetUserID).
		Str("target_user_email", targetUser.Email).
		Msg("admin reset user password")

	// Return the updated user (without password hash)
	updatedUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: targetUserID})
	if err != nil {
		return nil, system.NewHTTPError500("failed to get updated user: " + err.Error())
	}

	return updatedUser, nil
}

// adminMintUserAPIKey godoc
// @Summary Mint an API key for a user (Admin only)
// @Description Create (or return the existing) named API key owned by another user, so a trusted orchestrator can act as the people it runs work for instead of putting the whole fleet on one shared account. Idempotent per (user, name).
// @Tags    users
// @Success 200 {object} types.ApiKey
// @Param   id path string true "User ID"
// @Param   name query string true "Key name, e.g. the orchestrator's slug"
// @Router  /api/v1/admin/users/{id}/api-keys [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) adminMintUserAPIKey(_ http.ResponseWriter, req *http.Request) (*types.ApiKey, *system.HTTPError) {
	ctx := req.Context()
	adminUser := getRequestUser(req)

	if !adminUser.Admin {
		return nil, system.NewHTTPError403("only admins can mint API keys for other users")
	}

	targetUserID := mux.Vars(req)["id"]
	if targetUserID == "" {
		return nil, system.NewHTTPError400("user ID is required")
	}
	name := req.URL.Query().Get("name")
	if name == "" {
		return nil, system.NewHTTPError400("name is required so the key is identifiable and re-mintable")
	}

	// The target must already be a Helix user. This is the boundary that keeps
	// this endpoint safe once the orchestrator calling it is web-facing: signing
	// up there must not be enough to get a Helix identity minted for you. Both
	// sides share an IdP, so a person who has logged into Helix already has a row
	// here; one who hasn't is not someone we will act as.
	targetUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: targetUserID})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("user not found")
		}
		return nil, system.NewHTTPError500("failed to get user: " + err.Error())
	}

	// Via the controller, not the store: it generates the key material and stamps
	// the owner from the user passed in. Going straight to the store leaves Key
	// empty, which it rejects with "key not specified".
	// Optional: mint a restricted EMBED key instead of a full user key. An embed
	// key is browser-safe — it is confined, fail-closed, to the read surface of
	// the one spec task and session named here (see embedKeyAllows). This is what
	// lets an orchestrator put a live agent conversation in an iframe on an
	// untrusted public page without shipping a real credential to the visitor.
	//
	// Callers make the key name scope-unique (it encodes the ids), so the
	// idempotency check below already prevents a stale-scope key being reused.
	keyType := types.APIkeytypeAPI
	specTaskID := req.URL.Query().Get("spec_task_id")
	sessionID := req.URL.Query().Get("session_id")
	if req.URL.Query().Get("type") == string(types.APIkeytypeEmbed) {
		// At least ONE binding. An unbound embed key can address nothing, and
		// an unbound key that were allowed through would be a browser-safe
		// credential with no subject — the one shape this key type must never
		// take.
		//
		// A session with no spec task is legitimate: an org bot INSTANCE is a
		// bare session (session_role = org_bot_instance) with no task, and its
		// chat is embedded the same way a task's is. The task-scoped rules in
		// embedKeyAllows fail closed on their own when SpecTaskID is empty, so
		// such a key reaches its own session and nothing else.
		if specTaskID == "" && sessionID == "" {
			return nil, system.NewHTTPError400("spec_task_id or session_id is required for an embed key — an unbound embed key can address nothing")
		}
		keyType = types.APIkeytypeEmbed
	}
	// interactive=true: the embed may also drive its session's desktop. Only for
	// an embed key, and only with a session to drive. Callers put "interactive"
	// in the key name so the (user, name) idempotency below never hands a
	// read-only key back for an interactive request or the reverse.
	interactive := req.URL.Query().Get("interactive") == "true"
	if interactive && (keyType != types.APIkeytypeEmbed || sessionID == "") {
		return nil, system.NewHTTPError400("interactive=true needs type=embed and a session_id: it lets the key drive that session's desktop")
	}

	// Idempotent per (user, name, scope): an orchestrator mints on every login,
	// and a fresh key each time would leave a pile of live credentials behind.
	// Only an unhashed key matches: a hashed row's secret is gone, so returning
	// it would hand the caller a digest instead of a usable key.
	existing, err := apiServer.Store.ListAPIKeys(ctx, &store.ListAPIKeysQuery{
		Owner:     targetUserID,
		OwnerType: types.OwnerTypeUser,
	})
	if err != nil {
		return nil, system.NewHTTPError500("failed to list API keys: " + err.Error())
	}
	for _, key := range existing {
		if key.Name == name && !types.IsHashedAPIKey(key.Key) &&
			key.Type == keyType && key.SpecTaskID == specTaskID && key.SessionID == sessionID &&
			key.EmbedInteractive == interactive && !key.TaskConfined &&
			key.OrganizationID == "" && key.ProjectID == "" &&
			(key.AppID == nil || !key.AppID.Valid || key.AppID.String == "") {
			return sanitizeAPIKeyForResponse(key, false), nil
		}
	}

	created, err := apiServer.Controller.CreateAPIKey(ctx, targetUser, &types.ApiKey{
		Name:             name,
		Type:             keyType,
		SpecTaskID:       specTaskID,
		SessionID:        sessionID,
		EmbedInteractive: interactive,
	})
	if err != nil {
		return nil, system.NewHTTPError500("failed to create API key: " + err.Error())
	}

	log.Info().
		Str("admin_id", adminUser.ID).
		Str("target_user_id", targetUserID).
		Str("target_user_email", targetUser.Email).
		Str("key_name", name).
		Msg("admin minted an API key on behalf of a user")

	return sanitizeAPIKeyForResponse(created, false), nil
}

// adminDeleteUser godoc
// @Summary Delete a user (Admin only)
// @Description Permanently delete a user and all associated data. Only admins can use this endpoint.
// @Tags    users
// @Produce json
// @Param id path string true "User ID"
// @Success 200 {object} map[string]string "Success message"
// @Failure 400 {object} system.HTTPError "Invalid request"
// @Failure 403 {object} system.HTTPError "Not authorized"
// @Failure 404 {object} system.HTTPError "User not found"
// @Router /api/v1/admin/users/{id} [delete]
// @Security BearerAuth
func (apiServer *HelixAPIServer) adminDeleteUser(_ http.ResponseWriter, req *http.Request) (map[string]string, error) {
	ctx := req.Context()
	adminUser := getRequestUser(req)

	if !adminUser.Admin {
		return nil, system.NewHTTPError403("only admins can delete users")
	}

	targetUserID := mux.Vars(req)["id"]
	if targetUserID == "" {
		return nil, system.NewHTTPError400("user ID is required")
	}

	// Prevent admin from deleting themselves
	if targetUserID == adminUser.ID {
		return nil, system.NewHTTPError400("cannot delete your own account")
	}

	// Verify the target user exists
	targetUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: targetUserID})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("user not found")
		}
		return nil, system.NewHTTPError500("failed to get user: " + err.Error())
	}

	if httpErr := apiServer.deleteUserAccount(ctx, targetUser); httpErr != nil {
		return nil, httpErr
	}

	log.Info().
		Str("admin_id", adminUser.ID).
		Str("admin_email", adminUser.Email).
		Str("deleted_user_id", targetUserID).
		Str("deleted_user_email", targetUser.Email).
		Msg("admin deleted user")

	return map[string]string{
		"message": "user deleted successfully",
		"user_id": targetUserID,
	}, nil
}

// adminApproveUser godoc
// @Summary Approve a user (Admin only)
// @Description Approve a waitlisted user, removing them from the waitlist. Only admins can use this endpoint.
// @Tags    users
// @Produce json
// @Param id path string true "User ID"
// @Success 200 {object} types.User
// @Failure 400 {object} system.HTTPError "Invalid request"
// @Failure 403 {object} system.HTTPError "Not authorized"
// @Failure 404 {object} system.HTTPError "User not found"
// @Router /api/v1/admin/users/{id}/approve [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) adminApproveUser(_ http.ResponseWriter, req *http.Request) (*types.User, error) {
	ctx := req.Context()
	adminUser := getRequestUser(req)

	if !adminUser.Admin {
		return nil, system.NewHTTPError403("only admins can approve users")
	}

	targetUserID := mux.Vars(req)["id"]
	if targetUserID == "" {
		return nil, system.NewHTTPError400("user ID is required")
	}

	targetUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: targetUserID})
	if err != nil {
		return nil, system.NewHTTPError404("user not found")
	}

	updatedUser, err := apiServer.approveWaitlistedUser(ctx, targetUser, adminUser, "admin")
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	return updatedUser, nil
}

// approveWaitlistedUser takes a user off the waitlist and sends the
// EventWaitlistApproved email. It is the single approval path, used by the
// admin approve endpoint and by an org owner adding a waitlisted user to their
// org (an invitation vouches for the invitee). via is recorded in the log.
func (apiServer *HelixAPIServer) approveWaitlistedUser(ctx context.Context, targetUser *types.User, approver *types.User, via string) (*types.User, error) {
	targetUser.Waitlisted = false

	updatedUser, err := apiServer.Store.UpdateUser(ctx, targetUser)
	if err != nil {
		return nil, fmt.Errorf("failed to update user: %w", err)
	}

	log.Info().
		Str("approver_id", approver.ID).
		Str("approver_email", approver.Email).
		Str("via", via).
		Str("approved_user_id", targetUser.ID).
		Str("approved_user_email", targetUser.Email).
		Msg("approved waitlisted user")

	if apiServer.Controller == nil || apiServer.Controller.Options.Notifier == nil {
		return updatedUser, nil
	}
	// If the user had a trial pre-stashed by admin (via the trial-activate
	// endpoint), surface it in the email.
	firstName := strings.Split(targetUser.FullName, " ")[0]
	trialDays := 0
	if targetUser.TrialDaysOnFirstOrg != nil && *targetUser.TrialDaysOnFirstOrg > 0 {
		trialDays = *targetUser.TrialDaysOnFirstOrg
	}
	notifyErr := apiServer.Controller.Options.Notifier.Notify(ctx, &types.Notification{
		Event:        types.EventWaitlistApproved,
		Email:        targetUser.Email,
		FirstName:    firstName,
		TrialDays:    trialDays,
		TrialPending: trialDays > 0,
	})
	if notifyErr != nil {
		log.Error().
			Err(notifyErr).
			Str("user_id", targetUser.ID).
			Str("email", targetUser.Email).
			Msg("failed to send waitlist approval notification")
	}

	return updatedUser, nil
}

// Sandbox-absorbs-runner pivot: getSchedulerHeartbeats and deleteSlot
// removed — there's no scheduler and no slots any more.

// createAPIKey godoc
// @Summary Create a new API key
// @Description Create a new API key. With project_id (and type "api"), the key is scoped to that project: it reaches only the project's routes and the LLM proxy, and proxy usage is attributed to the project. Minting a project key requires write access to the project and a browser session, a personal API key, or an API key of the project's organization. Unknown body fields are refused. The legacy name query parameter mints a personal key and cannot be combined with a body.
// @Tags    api-keys
// @Param request body map[string]interface{} true "Request body with name, type, and app_id (app keys) or project_id (project keys)"
// @Success 200 {string} string "API key"
// @Router /api/v1/api_keys [post]
func (apiServer *HelixAPIServer) createAPIKey(_ http.ResponseWriter, req *http.Request) (string, error) {
	newAPIKey := &types.ApiKey{}
	name := req.URL.Query().Get("name")

	user := getRequestUser(req)
	ctx := req.Context()

	if isAgentScopedAPIKeyCaller(user) {
		return "", system.NewHTTPError403("a project- or session-scoped API key cannot manage API keys; use a personal API key or sign in")
	}
	if isScopedAPIKeyCaller(user) && !isOrgScopedAPIKey(user) {
		return "", system.NewHTTPError403("this scoped API key cannot create API keys; use a personal API key or sign in")
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		return "", err
	}
	if name != "" {
		// The query-string form mints a personal key. A body would be
		// ignored, so a request meant to mint a scoped key would silently
		// get an unscoped one.
		if len(bytes.TrimSpace(body)) > 0 {
			return "", system.NewHTTPError400("the name query parameter cannot be combined with a request body; send name in the body instead")
		}
		newAPIKey.Name = name
		newAPIKey.Type = types.APIkeytypeAPI
	} else {
		// For now we need to manually unmarshal the body because of the sql.NullString
		var objmap map[string]json.RawMessage
		err = json.Unmarshal(body, &objmap)
		if err != nil {
			return "", jsonDecodeHTTPError(err)
		}
		nameStr, httpErr := requiredJSONStringField(objmap, "name")
		if httpErr != nil {
			return "", httpErr
		}
		typeStr, httpErr := requiredJSONStringField(objmap, "type")
		if httpErr != nil {
			return "", httpErr
		}
		if _, ok := objmap["project_id"]; ok {
			createdKey, err := apiServer.createProjectAPIKey(ctx, user, body)
			if err != nil {
				return "", err
			}
			return createdKey.Key, nil
		}
		apiKeyStr, httpErr := requiredJSONStringField(objmap, "app_id")
		if httpErr != nil {
			return "", httpErr
		}
		newAPIKey.Name = nameStr
		newAPIKey.Type = types.APIKeyType(typeStr)
		// An empty app_id means no app: store NULL, since api_keys.app_id
		// references apps(id) (createFK in store/postgres.go) and an empty
		// string violates that key.
		if apiKeyStr != "" {
			newAPIKey.AppID = &sql.NullString{String: apiKeyStr, Valid: true}
		}
	}

	if newAPIKey.Type != types.APIkeytypeAPI && newAPIKey.Type != types.APIkeytypeApp {
		return "", system.NewHTTPError400(`invalid API key type: expected "api" or "app"`)
	}
	if newAPIKey.Type != types.APIkeytypeApp && newAPIKey.AppID != nil && newAPIKey.AppID.Valid && newAPIKey.AppID.String != "" {
		return "", system.NewHTTPError400("app_id is only valid for app keys")
	}

	// A scoped key must not mint an unscoped one: the new key would drop the
	// org/project/session scope (and, for an org key, the loss of global admin
	// that goes with it) and outlive the session it was issued for. App keys
	// stay allowed: they are confined to the chat endpoints, and the CLI mints
	// them for bots.
	if isScopedAPIKeyCaller(user) && newAPIKey.Type != types.APIkeytypeApp {
		return "", system.NewHTTPError403("a scoped API key cannot create API keys; use a personal API key or sign in")
	}
	// An app key acts for one agent, so the caller must be allowed to use
	// that agent (and a project-scoped caller only an agent of its project).
	if newAPIKey.Type == types.APIkeytypeApp {
		// A project or session key is handed to an agent for one piece of
		// work; an app key it minted would outlive that work.
		if isAgentScopedKey(user) {
			return "", system.NewHTTPError403("a project- or session-scoped API key cannot create app keys")
		}
		if newAPIKey.AppID == nil || newAPIKey.AppID.String == "" {
			return "", system.NewHTTPError400("app_id is required for an app key")
		}
		app, err := apiServer.Store.GetApp(ctx, newAPIKey.AppID.String)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", system.NewHTTPError404("app not found")
			}
			return "", err
		}
		if err := apiServer.authorizeUserToApp(ctx, user, app, types.ActionGet); err != nil {
			return "", system.NewHTTPError404("app not found")
		}
	}

	createdKey, err := apiServer.Controller.CreateAPIKey(ctx, user, newAPIKey)
	if err != nil {
		return "", err
	}
	return createdKey.Key, nil
}

// isScopedAPIKeyCaller reports whether the request was authenticated with an
// API key bound to an org, project, spec task, session or app. Such a key
// grants less than its owner's personal key, so it must not be able to read
// or create one.
func isScopedAPIKeyCaller(user *types.User) bool {
	if user == nil || user.TokenType != types.TokenTypeAPIKey {
		return false
	}
	return user.OrganizationID != "" || user.ProjectID != "" || user.SpecTaskID != "" ||
		user.SessionID != "" || user.AppID != "" ||
		(user.APIKeyType != types.APIkeytypeAPI && user.APIKeyType != types.APIkeytypeNone)
}

// isAgentScopedAPIKeyCaller reports whether the caller's key belongs to an
// agent (project, session, spec task or task-confined key). Such a key is
// never allowed to manage API keys.
func isAgentScopedAPIKeyCaller(user *types.User) bool {
	if user == nil {
		return false
	}
	return user.ProjectID != "" || user.SessionID != "" || user.SpecTaskID != "" || user.TaskConfined
}

// sanitizeAPIKeyForResponse returns a copy safe to send to a caller: it always
// carries the derived ID and display prefix, never exposes a stored hash, and
// with redactSecret replaces the secret with its prefix.
func sanitizeAPIKeyForResponse(key *types.ApiKey, redactSecret bool) *types.ApiKey {
	out := *key
	prefix := key.KeyPrefix
	if prefix == "" && !types.IsHashedAPIKey(key.Key) {
		prefix = types.APIKeyVisiblePrefix(key.Key)
	}
	out.ID = types.APIKeyID(key.Key)
	out.KeyPrefix = prefix
	if types.IsHashedAPIKey(out.Key) || redactSecret {
		out.Key = prefix
	}
	return &out
}

// redactAPIKeysForScopedCaller strips the secret from every key a scoped
// caller could use to widen its access. Every key other than the one the
// caller is presenting is reduced to its prefix, whatever its type, and a
// stored hash is never returned to any caller.
func redactAPIKeysForScopedCaller(user *types.User, keys []*types.ApiKey) []*types.ApiKey {
	scoped := isScopedAPIKeyCaller(user)
	out := make([]*types.ApiKey, 0, len(keys))
	for _, key := range keys {
		redact := scoped && (user == nil || key.Key != user.Token)
		out = append(out, sanitizeAPIKeyForResponse(key, redact))
	}
	return out
}

func containsType(keyType string, typesParam string) bool {
	if typesParam == "" {
		return false
	}

	typesList := strings.Split(typesParam, ",")
	for _, t := range typesList {
		if t == keyType {
			return true
		}
	}
	return false
}

func isPersonalAPIKey(key *types.ApiKey) bool {
	return key.IsPersonal()
}

// orgScopedKeyKeyInScope reports whether key is within an org-scoped caller's
// organization: either its own org label matches, or it is an app key whose
// app is authorized in that organization. preauthorizedAppID is an app the
// caller already authorized for this request.
func (apiServer *HelixAPIServer) orgScopedKeyKeyInScope(ctx context.Context, user *types.User, key *types.ApiKey, apps map[string]*types.App, preauthorizedAppID string) bool {
	if key == nil || user == nil {
		return false
	}
	if key.OrganizationID != "" && key.OrganizationID == user.OrganizationID {
		return true
	}
	if key.Type != types.APIkeytypeApp && (key.AppID == nil || !key.AppID.Valid || key.AppID.String == "") {
		return false
	}
	if key.AppID == nil || !key.AppID.Valid || key.AppID.String == "" {
		return false
	}
	appID := key.AppID.String
	app, ok := apps[appID]
	if !ok {
		loaded, err := apiServer.Store.GetApp(ctx, appID)
		if err != nil || loaded == nil {
			apps[appID] = nil
			return false
		}
		app = loaded
		apps[appID] = app
	}
	if app == nil || app.OrganizationID != user.OrganizationID {
		return false
	}
	if preauthorizedAppID != "" && appID == preauthorizedAppID {
		return true
	}
	return apiServer.authorizeUserToApp(ctx, user, app, types.ActionGet) == nil
}

// getAPIKeys godoc
// @Summary Get API keys
// @Description Get the caller's own API keys. With no filter, returns (creating it if needed) the caller's personal key. A caller authenticated with a scoped (org, project, session or app) API key cannot use the unfiltered form, and sees only the prefix of keys broader than the one it presents.
// @Tags    api-keys
// @Param types query string false "Filter by types (comma-separated list)"
// @Param app_id query string false "Filter by app ID"
// @Success 200 {array} types.ApiKey
// @Router /api/v1/api_keys [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getAPIKeys(_ http.ResponseWriter, req *http.Request) ([]*types.ApiKey, error) {
	user := getRequestUser(req)
	ctx := req.Context()

	if isAgentScopedAPIKeyCaller(user) {
		return nil, system.NewHTTPError403("a project- or session-scoped API key cannot list API keys; use a personal API key or sign in")
	}

	typesParam := req.URL.Query().Get("types")
	appIDParam := req.URL.Query().Get("app_id")
	if typesParam == "" && appIDParam == "" && isScopedAPIKeyCaller(user) {
		return nil, system.NewHTTPError403("a scoped API key cannot read the personal API key; use a personal API key or sign in")
	}

	orgScoped := isOrgScopedAPIKey(user)
	appCache := map[string]*types.App{}
	if orgScoped && appIDParam != "" {
		app, err := apiServer.Store.GetApp(ctx, appIDParam)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, system.NewHTTPError404("app not found")
			}
			return nil, err
		}
		if app == nil || app.OrganizationID != user.OrganizationID {
			return nil, system.NewHTTPError404("app not found")
		}
		if err := apiServer.authorizeUserToApp(ctx, user, app, types.ActionGet); err != nil {
			return nil, system.NewHTTPError404("app not found")
		}
		appCache[appIDParam] = app
	}

	apiKeys, err := apiServer.Controller.GetAPIKeys(ctx, user)
	if err != nil {
		return nil, err
	}

	if typesParam == "" && appIDParam == "" {
		var latest *types.ApiKey
		for _, key := range apiKeys {
			if isPersonalAPIKey(key) && (latest == nil || key.Created.After(latest.Created)) {
				latest = key
			}
		}
		if latest != nil {
			return redactAPIKeysForScopedCaller(user, []*types.ApiKey{latest}), nil
		}

		createdKey, err := apiServer.Controller.CreateAPIKey(ctx, user, &types.ApiKey{
			Name: "API Key",
			Type: types.APIkeytypeAPI,
		})
		if err != nil {
			return nil, err
		}
		return redactAPIKeysForScopedCaller(user, []*types.ApiKey{createdKey}), nil
	}

	includeAllTypes := typesParam == "all"
	filteredAPIKeys := []*types.ApiKey{}
	for _, key := range apiKeys {
		if typesParam != "" && !includeAllTypes && !containsType(string(key.Type), typesParam) {
			continue
		}
		if appIDParam != "" && (key.AppID == nil || !key.AppID.Valid || key.AppID.String != appIDParam) {
			continue
		}
		if orgScoped && !apiServer.orgScopedKeyKeyInScope(ctx, user, key, appCache, appIDParam) {
			continue
		}
		filteredAPIKeys = append(filteredAPIKeys, key)
	}

	return redactAPIKeysForScopedCaller(user, filteredAPIKeys), nil
}

// deleteAPIKey godoc
// @Summary Delete an API key
// @Description Delete an API key by its ID or secret
// @Tags    api-keys
// @Param key query string true "API key ID or secret to delete"
// @Success 200 {string} string "API key"
// @Router /api/v1/api_keys [delete]
func (apiServer *HelixAPIServer) deleteAPIKey(_ http.ResponseWriter, req *http.Request) (string, error) {
	user := getRequestUser(req)
	ctx := req.Context()

	if user == nil || user.ID == "" {
		return "", system.NewHTTPError401("unauthorized")
	}
	if isAgentScopedAPIKeyCaller(user) {
		return "", system.NewHTTPError403("a project- or session-scoped API key cannot delete API keys; use a personal API key or sign in")
	}
	if isScopedAPIKeyCaller(user) && !isOrgScopedAPIKey(user) {
		return "", system.NewHTTPError403("a scoped API key cannot delete API keys; use a personal or organization API key")
	}

	apiKey := req.URL.Query().Get("key")
	if apiKey == "" {
		return "", system.NewHTTPError400("key is required")
	}

	// A caller can name a key by its non-secret ID or by its secret. Both resolve
	// to the same ID, so lookup only ever walks the caller's own keys.
	keyID := apiKey
	if !types.IsAPIKeyID(keyID) {
		keyID = types.APIKeyID(apiKey)
	}
	keys, err := apiServer.Store.ListAPIKeys(ctx, &store.ListAPIKeysQuery{
		Owner:     user.ID,
		OwnerType: user.Type,
	})
	if err != nil {
		return "", err
	}
	var target *types.ApiKey
	for _, key := range keys {
		if types.APIKeyID(key.Key) == keyID {
			target = key
			break
		}
	}
	if target == nil || target.Owner != user.ID || target.OwnerType != user.Type {
		return "", system.NewHTTPError404("api key not found")
	}

	if isOrgScopedAPIKey(user) &&
		!apiServer.orgScopedKeyKeyInScope(ctx, user, target, map[string]*types.App{}, "") {
		return "", system.NewHTTPError403("this organization API key can only delete keys in its organization")
	}

	if err := apiServer.Store.DeleteAPIKey(ctx, target.Key); err != nil {
		return "", err
	}
	return apiKey, nil
}

// TODO: verify if this is actually used
func (apiServer *HelixAPIServer) checkAPIKey(_ http.ResponseWriter, req *http.Request) (*types.ApiKey, error) {
	ctx := req.Context()

	apiKey := req.URL.Query().Get("key")
	key, err := apiServer.Controller.CheckAPIKey(ctx, apiKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("api key not found")
		}
		return nil, err
	}
	// Report only on the caller's own keys. Anyone else's key reads as not
	// found, so the endpoint cannot be used to validate a key someone found
	// or to learn whose it is.
	user := getRequestUser(req)
	if user == nil || (key.Owner != user.ID && !isAdmin(user)) {
		return nil, system.NewHTTPError404("api key not found")
	}
	if isScopedAPIKeyCaller(user) {
		if isOrgScopedAPIKey(user) {
			if !apiServer.orgScopedKeyKeyInScope(ctx, user, key, map[string]*types.App{}, "") {
				return nil, system.NewHTTPError404("api key not found")
			}
		} else if user.Token == "" || types.APIKeyID(key.Key) != types.APIKeyID(user.Token) {
			return nil, system.NewHTTPError404("api key not found")
		}
	}
	return sanitizeAPIKeyForResponse(key, false), nil
}

// frontendLicenseInfo is the licence block of /api/v1/status. Who holds the
// licence, when it expires and what it allows is for deployment admins, the
// same audience as /api/v1/license. Other users only need to learn that the
// deployment is unlicensed (the SPA locks itself then), so they get no block
// at all while the licence is valid and {valid:false} when it is not.
func frontendLicenseInfo(decoded *license.License, admin bool) *types.FrontendLicenseInfo {
	valid := decoded.Valid && !decoded.Expired()
	if !admin {
		if valid {
			return nil
		}
		return &types.FrontendLicenseInfo{Valid: false}
	}
	info := &types.FrontendLicenseInfo{Valid: valid}
	info.Organization = decoded.Organization
	info.ValidUntil = decoded.ValidUntil
	info.Features.Users = decoded.Features.Users
	info.Limits.Users = decoded.Limits.Users
	info.Limits.Machines = decoded.Limits.Machines
	return info
}

// requiredJSONStringField reads a string field from a decoded JSON object,
// answering 400 with the field's name when it is absent or not a string.
func requiredJSONStringField(objmap map[string]json.RawMessage, key string) (string, *system.HTTPError) {
	raw, ok := objmap[key]
	if !ok {
		return "", system.NewHTTPError400(key + " is required")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", system.NewHTTPError400(fmt.Sprintf("Invalid request body: field %q must be a string", key))
	}
	return value, nil
}
