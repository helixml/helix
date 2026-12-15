// Package memorystore provides an in-memory implementation of store.Store for testing.
//
// It implements the methods used by the WebSocket sync handlers
// (websocket_external_agent_sync.go). Unimplemented methods will panic via
// the embedded nil store.Store interface, providing a clear stack trace when
// an unexpected method is called.
package memorystore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/datatypes"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// MemoryStore implements store.Store with in-memory maps.
// Only methods used by the WebSocket sync handlers are implemented.
// All other methods panic via the embedded nil store.Store interface.
type MemoryStore struct {
	store.Store // embedded nil — panics on unimplemented methods (gives clear stack trace)

	sessions     map[string]*types.Session
	interactions map[string]*types.Interaction
	apps         map[string]*types.App
	projects     map[string]*types.Project
	specTasks    map[string]*types.SpecTask
	workSessions map[string]*types.SpecTaskWorkSession
	zedThreads   map[string]*types.SpecTaskZedThread
	prompts      map[string]*types.PromptHistoryEntry // prompt_history_entries by id
	goldenBuilds map[string]*types.SandboxCacheState  // golden_builds by projectID/sandboxID
	// planningSessionClaims tracks the atomic claim set by
	// SetPlanningSessionIDIfEmpty; keyed by taskID, value is the winning
	// sessionID. Allocated lazily.
	planningSessionClaims map[string]string
	mu                    sync.RWMutex

	// OnInteractionUpdated is called after every UpdateInteraction call.
	// Test binaries use this to detect completion events.
	OnInteractionUpdated func(*types.Interaction)
}

// New creates a new in-memory store.
func New() *MemoryStore {
	return &MemoryStore{
		sessions:     make(map[string]*types.Session),
		interactions: make(map[string]*types.Interaction),
		apps:         make(map[string]*types.App),
		projects:     make(map[string]*types.Project),
		specTasks:    make(map[string]*types.SpecTask),
		workSessions: make(map[string]*types.SpecTaskWorkSession),
		zedThreads:   make(map[string]*types.SpecTaskZedThread),
		prompts:      make(map[string]*types.PromptHistoryEntry),
		goldenBuilds: make(map[string]*types.SandboxCacheState),
	}
}

func (m *MemoryStore) GetSystemSettings(_ context.Context) (*types.SystemSettings, error) {
	return &types.SystemSettings{}, nil
}

// --- Test validation helpers (not part of store.Store interface) ---

// GetAllSessions returns all sessions for test validation.
func (m *MemoryStore) GetAllSessions() []*types.Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*types.Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		cp := *s
		result = append(result, &cp)
	}
	return result
}

// GetAllInteractions returns all interactions for test validation.
func (m *MemoryStore) GetAllInteractions() []*types.Interaction {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*types.Interaction, 0, len(m.interactions))
	for _, i := range m.interactions {
		cp := *i
		result = append(result, &cp)
	}
	return result
}

// --- Session methods ---

func (m *MemoryStore) GetSession(_ context.Context, id string) (*types.Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *s
	return &cp, nil
}

func (m *MemoryStore) GetSessionIncludingDeleted(ctx context.Context, id string) (*types.Session, error) {
	return m.GetSession(ctx, id)
}

func (m *MemoryStore) CreateSession(_ context.Context, session types.Session) (*types.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session.ID == "" {
		session.ID = system.GenerateSessionID()
	}
	if session.Created.IsZero() {
		session.Created = time.Now()
	}
	if session.Updated.IsZero() {
		session.Updated = time.Now()
	}
	cp := session
	m.sessions[session.ID] = &cp
	return &cp, nil
}

func (m *MemoryStore) UpdateSession(_ context.Context, session types.Session) (*types.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session.Updated = time.Now()
	cp := session
	m.sessions[session.ID] = &cp
	return &cp, nil
}

func (m *MemoryStore) UpdateSessionMetadata(_ context.Context, sessionID string, metadata types.SessionMetadata) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return store.ErrNotFound
	}
	session.Metadata = metadata
	session.Updated = time.Now()
	return nil
}

func (m *MemoryStore) SetSessionProviderRecovery(_ context.Context, sessionID string, recovery *types.ProviderRecovery) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return store.ErrNotFound
	}
	session.Metadata.Recovery = recovery
	return nil
}

func (m *MemoryStore) ClearSessionProviderRecovery(_ context.Context, sessionID, promptID, interactionID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return false, store.ErrNotFound
	}
	state := session.Metadata.Recovery
	if state == nil || state.PromptID != promptID || state.InteractionID != interactionID {
		return false, nil
	}
	session.Metadata.Recovery = nil
	return true, nil
}

func (m *MemoryStore) RecordSessionAgentConfigApplied(_ context.Context, sessionID string, appliedAt time.Time, handoffDelivered bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return store.ErrNotFound
	}
	session.Metadata.AgentConfigAppliedAt = appliedAt
	if handoffDelivered {
		session.Metadata.AgentHandoffDeliveredAt = appliedAt
	}
	return nil
}

func (m *MemoryStore) TouchSession(_ context.Context, sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[sessionID]; ok {
		s.Updated = time.Now()
	}
	return nil
}

func (m *MemoryStore) ClaimSessionAutoRestart(_ context.Context, sessionID string, restartedAt, before time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return false, store.ErrNotFound
	}
	if !session.Metadata.LastAutoRestartAt.IsZero() && !session.Metadata.LastAutoRestartAt.Before(before) {
		return false, nil
	}
	session.Metadata.LastAutoRestartAt = restartedAt
	return true, nil
}

func (m *MemoryStore) ListSessions(_ context.Context, query store.ListSessionsQuery) ([]*types.Session, int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*types.Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if query.OrganizationID != "" && s.OrganizationID != query.OrganizationID {
			continue
		}
		if query.OrganizationID == "" && !query.AnyOrganization && s.OrganizationID != "" {
			continue
		}
		if len(query.ProviderRecoveryProviders) > 0 && (s.Metadata.Recovery == nil || !containsString(query.ProviderRecoveryProviders, s.Metadata.Recovery.Provider)) {
			continue
		}
		if len(query.CodeAgentModels) > 0 &&
			(s.Metadata.CodeAgentConfig == nil || !containsString(query.CodeAgentModels, s.Metadata.CodeAgentConfig.Model)) &&
			(s.Metadata.CodeAgentOverrides == nil || !containsString(query.CodeAgentModels, s.Metadata.CodeAgentOverrides.Model)) {
			continue
		}
		if query.RestrictToProjects && !containsString(query.ProjectIDs, s.ProjectID) {
			continue
		}
		if query.SpecTaskID != "" && s.Metadata.SpecTaskID != query.SpecTaskID {
			continue
		}
		if query.ExternalAgentID != "" && s.Metadata.ExternalAgentID != query.ExternalAgentID {
			continue
		}
		cp := *s
		if query.SortBy == "last_message" {
			for _, interaction := range m.interactions {
				if interaction.SessionID != s.ID {
					continue
				}
				if cp.LastMessageAt == nil || interaction.Created.After(*cp.LastMessageAt) {
					lastMessageAt := interaction.Created
					cp.LastMessageAt = &lastMessageAt
				}
			}
		}
		result = append(result, &cp)
	}
	// Sort by the requested key, like production.
	sort.Slice(result, func(a, b int) bool {
		if query.SortBy == "last_message" {
			left := result[a].Created
			if result[a].LastMessageAt != nil {
				left = *result[a].LastMessageAt
			}
			right := result[b].Created
			if result[b].LastMessageAt != nil {
				right = *result[b].LastMessageAt
			}
			if !left.Equal(right) {
				return left.After(right)
			}
		}
		return result[a].Created.After(result[b].Created)
	})
	// Apply PerPage limit
	if query.PerPage > 0 && len(result) > query.PerPage {
		result = result[:query.PerPage]
	}
	return result, int64(len(result)), nil
}

func (m *MemoryStore) ListSessionsByOwner(_ context.Context, ownerID string) ([]*types.Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*types.Session, 0)
	for _, s := range m.sessions {
		if s.Owner == ownerID {
			cp := *s
			result = append(result, &cp)
		}
	}
	return result, nil
}

// --- Interaction methods ---

func (m *MemoryStore) ListStuckWaitingInteractions(_ context.Context, _ time.Time, _ int) ([]*types.Interaction, error) {
	return nil, nil
}

func (m *MemoryStore) CountAutoWakeAttemptsSince(_ context.Context, _ string, _ time.Time) (int64, error) {
	return 0, nil
}

func (m *MemoryStore) IncrementInteractionAutoWakeCount(_ context.Context, id string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i, ok := m.interactions[id]; ok {
		i.AutoWakeCount++
		return i.AutoWakeCount, nil
	}
	return 0, store.ErrNotFound
}

func (m *MemoryStore) GetInteraction(_ context.Context, id string) (*types.Interaction, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	i, ok := m.interactions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *i
	return &cp, nil
}

func (m *MemoryStore) GetLatestInteractionByPromptID(_ context.Context, promptID string) (*types.Interaction, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest *types.Interaction
	for _, interaction := range m.interactions {
		if interaction.PromptID == promptID && (latest == nil || interaction.Created.After(latest.Created) || (interaction.Created.Equal(latest.Created) && interaction.ID > latest.ID)) {
			latest = interaction
		}
	}
	if latest == nil {
		return nil, nil
	}
	cp := *latest
	return &cp, nil
}

func (m *MemoryStore) GetInteractionsSummary(_ context.Context, sessionID string, generationID int) (int64, time.Time, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var count int64
	var maxUpdated time.Time
	for _, i := range m.interactions {
		if i.SessionID != sessionID {
			continue
		}
		if generationID > 0 && i.GenerationID != generationID {
			continue
		}
		count++
		if i.Updated.After(maxUpdated) {
			maxUpdated = i.Updated
		}
	}
	return count, maxUpdated, nil
}

func (m *MemoryStore) CreateInteraction(_ context.Context, interaction *types.Interaction) (*types.Interaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if interaction.ID == "" {
		interaction.ID = system.GenerateInteractionID()
	}
	if interaction.Created.IsZero() {
		interaction.Created = time.Now()
	}
	if interaction.Updated.IsZero() {
		interaction.Updated = time.Now()
	}
	if interaction.ExternalAgentUserEntryID != "" {
		for id, other := range m.interactions {
			if id != interaction.ID && other.SessionID == interaction.SessionID && other.GenerationID == interaction.GenerationID &&
				other.ExternalAgentUserThreadID == interaction.ExternalAgentUserThreadID &&
				other.ExternalAgentUserEntryID == interaction.ExternalAgentUserEntryID &&
				other.PromptMessage == interaction.PromptMessage {
				return nil, store.ErrDuplicateExternalAgentUserEntry
			}
		}
	}
	cp := *interaction
	if existing, ok := m.interactions[interaction.ID]; ok {
		cp.PendingQuestion = existing.PendingQuestion
		cp.QuestionHistory = existing.QuestionHistory
		cp.QuestionSubmission = existing.QuestionSubmission
		cp.ThreadReseeds = existing.ThreadReseeds
	}
	m.interactions[interaction.ID] = &cp
	return &cp, nil
}

func (m *MemoryStore) UpdateInteraction(_ context.Context, interaction *types.Interaction) (*types.Interaction, error) {
	m.mu.Lock()
	cp := *interaction
	if existing, ok := m.interactions[interaction.ID]; ok {
		cp.PendingQuestion = existing.PendingQuestion
		cp.QuestionHistory = existing.QuestionHistory
		cp.Provenance = existing.Provenance
		cp.QuestionSubmission = existing.QuestionSubmission
		cp.ThreadReseeds = existing.ThreadReseeds
	}
	m.interactions[interaction.ID] = &cp
	cb := m.OnInteractionUpdated
	m.mu.Unlock()

	if cb != nil {
		cb(&cp)
	}
	return &cp, nil
}

// UpdateInteractionStreamingFields mirrors the Postgres column-scoped write
// from the streaming flush path. It only touches response content / Zed
// offset+id, so a concurrent state transition (cancel / complete) is never
// clobbered. Matches the lost-update fix in websocket_external_agent_sync.go.
func (m *MemoryStore) UpdateInteractionStreamingFields(_ context.Context, interactionID string, generationID int, responseMessage string, responseEntries datatypes.JSON, lastZedMessageOffset int, lastZedMessageID string) error {
	m.mu.Lock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		m.mu.Unlock()
		return nil
	}
	existing.ResponseMessage = responseMessage
	existing.ResponseEntries = responseEntries
	existing.LastZedMessageOffset = lastZedMessageOffset
	existing.LastZedMessageID = lastZedMessageID
	existing.Updated = time.Now()
	cp := *existing
	cb := m.OnInteractionUpdated
	m.mu.Unlock()

	if cb != nil {
		cb(&cp)
	}
	return nil
}

func (m *MemoryStore) SetInteractionPendingQuestion(_ context.Context, interactionID string, generationID int, question *types.PendingQuestion) (*types.Interaction, bool, error) {
	if interactionID == "" || question == nil || question.RequestID == "" {
		return nil, false, errors.New("interaction_id and question request_id are required")
	}
	m.mu.Lock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		m.mu.Unlock()
		return nil, false, store.ErrNotFound
	}
	if existing.State != types.InteractionStateWaiting || existing.PendingQuestion != nil {
		cp := *existing
		m.mu.Unlock()
		return &cp, false, nil
	}
	for _, resolved := range existing.QuestionHistory {
		if resolved.RequestID == question.RequestID {
			cp := *existing
			m.mu.Unlock()
			return &cp, false, nil
		}
	}
	questionCopy := *question
	if questionCopy.AskedAt.IsZero() {
		questionCopy.AskedAt = time.Now()
	}
	existing.PendingQuestion = &questionCopy
	existing.Updated = time.Now()
	cp := *existing
	cb := m.OnInteractionUpdated
	m.mu.Unlock()
	if cb != nil {
		cb(&cp)
	}
	return &cp, true, nil
}

func (m *MemoryStore) ResolveInteractionPendingQuestion(_ context.Context, interactionID string, generationID int, requestID, outcome string, answers map[string]string, answeredBy func(*types.QuestionSubmission) types.TurnProvenance) (*types.Interaction, bool, error) {
	m.mu.Lock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		m.mu.Unlock()
		return nil, false, store.ErrNotFound
	}
	if existing.PendingQuestion == nil || existing.PendingQuestion.RequestID != requestID {
		cp := *existing
		m.mu.Unlock()
		return &cp, false, nil
	}
	existing.QuestionHistory = append(existing.QuestionHistory, types.NewResolvedQuestion(existing.PendingQuestion, outcome, answers, answeredBy(existing.SubmissionFor(requestID))))
	existing.PendingQuestion = nil
	existing.QuestionSubmission = nil
	existing.Updated = time.Now()
	cp := *existing
	cb := m.OnInteractionUpdated
	m.mu.Unlock()
	if cb != nil {
		cb(&cp)
	}
	return &cp, true, nil
}

func (m *MemoryStore) RecordInteractionQuestionSubmission(_ context.Context, interactionID string, generationID int, requestID string, submission types.QuestionSubmission) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		return false, store.ErrNotFound
	}
	if existing.PendingQuestion == nil || existing.PendingQuestion.RequestID != requestID || existing.QuestionSubmission != nil {
		return false, nil
	}
	submission.RequestID = requestID
	existing.QuestionSubmission = &submission
	existing.Updated = time.Now()
	return true, nil
}

func (m *MemoryStore) ClearInteractionQuestionSubmission(_ context.Context, interactionID string, generationID int, requestID, submissionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		return store.ErrNotFound
	}
	if sub := existing.SubmissionFor(requestID); sub != nil && sub.ID == submissionID {
		existing.QuestionSubmission = nil
		existing.Updated = time.Now()
	}
	return nil
}

// settlePendingQuestion mirrors the Postgres terminal transitions: an ended
// turn's open question is recorded as cancelled by Helix. Caller holds m.mu.
func settlePendingQuestion(existing *types.Interaction) {
	if existing.PendingQuestion != nil {
		existing.QuestionHistory = append(existing.QuestionHistory, types.NewResolvedQuestion(
			existing.PendingQuestion, "cancelled", nil, types.SystemTurn(types.SystemTurnQuestionSettled)))
		existing.PendingQuestion = nil
	}
	existing.QuestionSubmission = nil
}

func (m *MemoryStore) BindInteractionExternalAgentRequest(_ context.Context, interactionID string, generationID int, requestID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID || existing.State != types.InteractionStateWaiting {
		return false, nil
	}
	existing.ExternalAgentRequestID = requestID
	return true, nil
}

func (m *MemoryStore) AppendInteractionThreadReseed(_ context.Context, interactionID string, generationID int, reseed types.ThreadReseed) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		return store.ErrNotFound
	}
	existing.ThreadReseeds = append(existing.ThreadReseeds, reseed)
	existing.Updated = time.Now()
	return nil
}

func (m *MemoryStore) MarkInteractionExternalAgentDispatched(_ context.Context, interactionID string, generationID int, requestID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID || existing.State != types.InteractionStateWaiting {
		return false, nil
	}
	now := time.Now()
	existing.ExternalAgentRequestID = requestID
	existing.ExternalAgentDispatchedAt = &now
	existing.Updated = now
	return true, nil
}

func (m *MemoryStore) ClearInteractionExternalAgentDispatched(_ context.Context, interactionID string, generationID int, requestID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if ok && existing.GenerationID == generationID && existing.State == types.InteractionStateWaiting && existing.ExternalAgentRequestID == requestID {
		existing.ExternalAgentDispatchedAt = nil
	}
	return nil
}

func (m *MemoryStore) RequestInteractionCancellationIfWaiting(_ context.Context, interactionID string, generationID int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID || existing.State != types.InteractionStateWaiting {
		return false, nil
	}
	now := time.Now()
	existing.ExternalAgentCancelRequestedAt = &now
	existing.Updated = now
	return true, nil
}

func (m *MemoryStore) MarkInteractionInterruptedIfWaiting(_ context.Context, interactionID string, generationID int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID || existing.State != types.InteractionStateWaiting {
		return false, nil
	}
	now := time.Now()
	settlePendingQuestion(existing)
	existing.State = types.InteractionStateInterrupted
	existing.Completed = now
	existing.Updated = now
	return true, nil
}

func (m *MemoryStore) GetInteractionByExternalAgentUserEntry(_ context.Context, sessionID string, generationID int, threadID, entryID string) (*types.Interaction, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest *types.Interaction
	for _, interaction := range m.interactions {
		if interaction.SessionID != sessionID || interaction.GenerationID != generationID ||
			interaction.ExternalAgentUserThreadID != threadID || interaction.ExternalAgentUserEntryID != entryID {
			continue
		}
		if latest == nil || interaction.Created.After(latest.Created) {
			cp := *interaction
			latest = &cp
		}
	}
	if latest == nil {
		return nil, store.ErrNotFound
	}
	return latest, nil
}

func (m *MemoryStore) GetInteractionByExternalAgentRequestID(_ context.Context, requestID string) (*types.Interaction, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest *types.Interaction
	for _, interaction := range m.interactions {
		if interaction.ExternalAgentRequestID != requestID {
			continue
		}
		if latest == nil || interaction.Created.After(latest.Created) {
			cp := *interaction
			latest = &cp
		}
	}
	if latest == nil {
		return nil, store.ErrNotFound
	}
	return latest, nil
}

// MarkInteractionCompleteIfWaiting transitions Waiting → Complete atomically.
// Returns true only if the row was actually transitioned, so a streaming flush
// cannot resurrect a cancelled or errored turn as "complete".
func (m *MemoryStore) MarkInteractionCompleteIfWaiting(_ context.Context, interactionID string, generationID int) (bool, error) {
	m.mu.Lock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID {
		m.mu.Unlock()
		return false, nil
	}
	if existing.State != types.InteractionStateWaiting {
		m.mu.Unlock()
		return false, nil
	}
	settlePendingQuestion(existing)
	existing.State = types.InteractionStateComplete
	existing.Completed = time.Now()
	existing.Updated = time.Now()
	cp := *existing
	cb := m.OnInteractionUpdated
	m.mu.Unlock()

	if cb != nil {
		cb(&cp)
	}
	return true, nil
}

func (m *MemoryStore) MarkInteractionErrorIfWaiting(_ context.Context, interactionID string, generationID int, reason string) (bool, error) {
	m.mu.Lock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID || existing.State != types.InteractionStateWaiting {
		m.mu.Unlock()
		return false, nil
	}
	settlePendingQuestion(existing)
	existing.State = types.InteractionStateError
	existing.Error = reason
	existing.Completed = time.Now()
	existing.Updated = time.Now()
	cp := *existing
	cb := m.OnInteractionUpdated
	m.mu.Unlock()

	if cb != nil {
		cb(&cp)
	}
	return true, nil
}

func (m *MemoryStore) MarkStaleInteractionErrorIfWaiting(_ context.Context, interactionID string, generationID int, observedUpdated time.Time, reason string) (bool, error) {
	m.mu.Lock()
	existing, ok := m.interactions[interactionID]
	if !ok || existing.GenerationID != generationID || existing.State != types.InteractionStateWaiting || !existing.Updated.Equal(observedUpdated) {
		m.mu.Unlock()
		return false, nil
	}
	settlePendingQuestion(existing)
	existing.State = types.InteractionStateError
	existing.Error = reason
	existing.Completed = time.Now()
	existing.Updated = time.Now()
	cp := *existing
	cb := m.OnInteractionUpdated
	m.mu.Unlock()

	if cb != nil {
		cb(&cp)
	}
	return true, nil
}

func (m *MemoryStore) ListInteractions(_ context.Context, query *types.ListInteractionsQuery) ([]*types.Interaction, int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var result []*types.Interaction
	for _, i := range m.interactions {
		if query.SessionID != "" && i.SessionID != query.SessionID {
			continue
		}
		if query.PromptID != "" && i.PromptID != query.PromptID {
			continue
		}
		// GenerationID 0 is the default; -1 means "all generations"
		if query.GenerationID >= 0 && i.GenerationID != query.GenerationID {
			continue
		}
		if query.HasPendingQuestion &&
			(i.State != types.InteractionStateWaiting || i.PendingQuestion == nil) {
			continue
		}
		if !query.HasPendingQuestion && query.State != "" && i.State != query.State {
			continue
		}
		if query.CompletedSuccessfully &&
			(i.State != types.InteractionStateComplete || i.Completed.IsZero() || i.Error != "") {
			continue
		}
		cp := *i
		result = append(result, &cp)
	}
	desc := strings.Contains(strings.ToLower(query.Order), "desc")
	sort.Slice(result, func(a, b int) bool {
		if result[a].Created.Equal(result[b].Created) {
			if desc {
				return result[a].ID > result[b].ID
			}
			return result[a].ID < result[b].ID
		}
		if desc {
			return result[a].Created.After(result[b].Created)
		}
		return result[a].Created.Before(result[b].Created)
	})
	// Apply PerPage limit
	if query.PerPage > 0 && len(result) > query.PerPage {
		result = result[:query.PerPage]
	}
	return result, int64(len(result)), nil
}

// ClearSessionInteractions deletes every interaction for a session,
// mirroring the gorm store's atomic delete-by-session_id. Idempotent: a
// session with no interactions is a no-op. Backs the clear-session
// coordinator (and the org spawner's pre-reactivation clear).
func (m *MemoryStore) ClearSessionInteractions(_ context.Context, sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, i := range m.interactions {
		if i.SessionID == sessionID {
			delete(m.interactions, id)
		}
	}
	return nil
}

// --- Stubs for methods called in goroutines (prevent panics) ---

// Design review comments — always return "not found" (no comments in test)
func (m *MemoryStore) GetCommentByInteractionID(_ context.Context, _ string) (*types.SpecTaskDesignReviewComment, error) {
	return nil, store.ErrNotFound
}

func (m *MemoryStore) GetCommentByRequestID(_ context.Context, _ string) (*types.SpecTaskDesignReviewComment, error) {
	return nil, store.ErrNotFound
}

func (m *MemoryStore) UpdateSpecTaskDesignReviewComment(_ context.Context, _ *types.SpecTaskDesignReviewComment) error {
	return nil
}

// Pending comments — always return nil (no comments queued)
func (m *MemoryStore) GetPendingCommentByPlanningSessionID(_ context.Context, _ string) (*types.SpecTaskDesignReviewComment, error) {
	return nil, nil
}

func (m *MemoryStore) IsCommentBeingProcessedForSession(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (m *MemoryStore) GetNextQueuedCommentForSession(_ context.Context, _ string) (*types.SpecTaskDesignReviewComment, error) {
	return nil, nil
}

func (m *MemoryStore) GetSessionsWithPendingComments(_ context.Context) ([]string, error) {
	return nil, nil
}

func (m *MemoryStore) ResetStuckComments(_ context.Context) (int64, error) {
	return 0, nil
}

// Prompt queue — real in-memory implementation so the WebSocket-sync e2e can
// drive the production queue path (enqueue → processPendingPromptsForSession →
// sendQueuedPromptToSession). Claim semantics mirror the Postgres selectors:
// pick the oldest pending/failed row for the session and atomically flip it to
// 'sending' before returning.

func (m *MemoryStore) CreatePromptHistoryEntry(_ context.Context, entry *types.PromptHistoryEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *entry
	m.prompts[entry.ID] = &cp
	return nil
}

func (m *MemoryStore) CreatePromptHistoryEntryIfAbsent(_ context.Context, entry *types.PromptHistoryEntry) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.prompts[entry.ID]; ok {
		return false, nil
	}
	cp := *entry
	m.prompts[entry.ID] = &cp
	return true, nil
}

func (m *MemoryStore) GetPromptHistoryEntry(_ context.Context, id string) (*types.PromptHistoryEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry := m.prompts[id]
	if entry == nil {
		return nil, nil
	}
	cp := *entry
	return &cp, nil
}

func (m *MemoryStore) ListPromptHistoryBySession(_ context.Context, sessionID string) ([]*types.PromptHistoryEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*types.PromptHistoryEntry
	for _, p := range m.prompts {
		if p.SessionID == sessionID && p.DeletedAt == nil {
			cp := *p
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (m *MemoryStore) GetLatestActivationPromptHistoryEntry(_ context.Context, sessionID string) (*types.PromptHistoryEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	prefix := system.PromptHistoryPrefix + "activation_"
	var latest *types.PromptHistoryEntry
	for _, entry := range m.prompts {
		if entry.SessionID != sessionID || !strings.HasPrefix(entry.ID, prefix) {
			continue
		}
		if latest == nil || entry.CreatedAt.After(latest.CreatedAt) ||
			(entry.CreatedAt.Equal(latest.CreatedAt) && entry.ID > latest.ID) {
			latest = entry
		}
	}
	if latest == nil {
		return nil, nil
	}
	cp := *latest
	return &cp, nil
}

// claimNextPrompt finds the oldest pending/failed prompt for the session
// matching the interrupt filter and flips it to 'sending'. interruptFilter:
// nil = any, else must match.
func (m *MemoryStore) claimNextPrompt(sessionID string, interruptFilter *bool) *types.PromptHistoryEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *types.PromptHistoryEntry
	for _, p := range m.prompts {
		if p.SessionID != sessionID || p.DeletedAt != nil {
			continue
		}
		if p.Status != "pending" && p.Status != "failed" {
			continue
		}
		if interruptFilter != nil && p.Interrupt != *interruptFilter {
			continue
		}
		if best == nil || p.CreatedAt.Before(best.CreatedAt) {
			best = p
		}
	}
	if best == nil {
		return nil
	}
	best.Status = "sending"
	cp := *best
	return &cp
}

func (m *MemoryStore) GetNextPendingPrompt(_ context.Context, sessionID string) (*types.PromptHistoryEntry, error) {
	no := false
	return m.claimNextPrompt(sessionID, &no), nil
}

func (m *MemoryStore) GetAnyPendingPrompt(_ context.Context, sessionID string) (*types.PromptHistoryEntry, error) {
	// Interrupt-first: try interrupt prompts, then any.
	yes := true
	if p := m.claimNextPrompt(sessionID, &yes); p != nil {
		return p, nil
	}
	return m.claimNextPrompt(sessionID, nil), nil
}

func (m *MemoryStore) GetNextInterruptPrompt(_ context.Context, sessionID string) (*types.PromptHistoryEntry, error) {
	yes := true
	return m.claimNextPrompt(sessionID, &yes), nil
}

func (m *MemoryStore) GetNextSteerPrompt(_ context.Context, sessionID string) (*types.PromptHistoryEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *types.PromptHistoryEntry
	for _, p := range m.prompts {
		if p.SessionID != sessionID || p.DeletedAt != nil || !p.Steer || p.Interrupt {
			continue
		}
		if p.Status != "pending" && p.Status != "failed" {
			continue
		}
		if best == nil || p.CreatedAt.Before(best.CreatedAt) {
			best = p
		}
	}
	if best == nil {
		return nil, nil
	}
	best.Status = "sending"
	cp := *best
	return &cp, nil
}

func (m *MemoryStore) setPromptStatus(id, status string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.prompts[id]; ok {
		p.Status = status
	}
}

func (m *MemoryStore) MarkPromptAsPending(_ context.Context, id string) error {
	m.setPromptStatus(id, "pending")
	return nil
}

func (m *MemoryStore) RecoverProviderPrompt(_ context.Context, sessionID, promptID string, now, nextCheckAt time.Time, maxAttempts int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return false, store.ErrNotFound
	}
	state := session.Metadata.Recovery
	if state == nil {
		return false, nil
	}
	prompt := m.prompts[promptID]
	interaction := m.interactions[state.InteractionID]
	var latest *types.Interaction
	for _, candidate := range m.interactions {
		if candidate.SessionID == sessionID && candidate.PromptID == promptID &&
			(latest == nil || candidate.Created.After(latest.Created) || (candidate.Created.Equal(latest.Created) && candidate.ID > latest.ID)) {
			latest = candidate
		}
	}
	if state.PromptID != promptID || state.Attempts >= maxAttempts || state.NextCheckAt.After(now) ||
		interaction == nil || latest != interaction || interaction.State != types.InteractionStateError ||
		prompt == nil || prompt.SessionID != sessionID || prompt.Status != "sent" || prompt.DeletedAt != nil {
		return false, nil
	}
	state.Attempts++
	state.NextCheckAt = nextCheckAt
	prompt.Status = "pending"
	prompt.NextRetryAt = nil
	prompt.ErrorMessage = ""
	return true, nil
}

func (m *MemoryStore) RecoverFailedPrompt(_ context.Context, sessionID, promptID, interactionID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[sessionID]
	if session == nil {
		return false, store.ErrNotFound
	}
	prompt := m.prompts[promptID]
	interaction := m.interactions[interactionID]
	var latest *types.Interaction
	for _, candidate := range m.interactions {
		if candidate.SessionID == sessionID && candidate.PromptID == promptID &&
			(latest == nil || candidate.Created.After(latest.Created) || (candidate.Created.Equal(latest.Created) && candidate.ID > latest.ID)) {
			latest = candidate
		}
	}
	if prompt == nil || prompt.SessionID != sessionID || (prompt.Status != "sent" && prompt.Status != "sending") || prompt.DeletedAt != nil ||
		interaction == nil || latest != interaction || interaction.State != types.InteractionStateError {
		return false, nil
	}
	prompt.Status = "pending"
	prompt.NextRetryAt = nil
	prompt.ErrorMessage = ""
	return true, nil
}

// RevertPromptToPending mirrors the Postgres store: back to pending with
// next_retry_at and error_message cleared, and crucially without touching
// RetryCount (a busy-defer is not a failure). The field clearing matters for
// parity — a stale NextRetryAt would gate re-selection, and a stale
// ErrorMessage would keep the UI showing "Failed - retrying" for a prompt that
// is merely waiting.
func (m *MemoryStore) RevertPromptToPending(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.prompts[id]; ok {
		p.Status = "pending"
		p.NextRetryAt = nil
		p.ErrorMessage = ""
	}
	return nil
}
func (m *MemoryStore) MarkPromptAsSent(_ context.Context, id string) error {
	m.setPromptStatus(id, "sent")
	return nil
}
func (m *MemoryStore) MarkPromptAsFailed(_ context.Context, id string, _ string) error {
	m.setPromptStatus(id, "failed")
	return nil
}

// GetCommentByPromptID — the e2e drives plain queue prompts, not design-review
// comments, so no comment is ever linked to a prompt: return not found.
func (m *MemoryStore) GetCommentByPromptID(_ context.Context, _ string) (*types.SpecTaskDesignReviewComment, error) {
	return nil, store.ErrNotFound
}
func (m *MemoryStore) MarkPromptAsCrashed(_ context.Context, _ string, _ string) error {
	return nil
}
func (m *MemoryStore) ResetCrashedPromptsForSession(_ context.Context, _ string) (int, error) {
	return 0, nil
}
func (m *MemoryStore) ReconcileStuckSendingPrompts(_ context.Context) (int, error) {
	return 0, nil
}
func (m *MemoryStore) RequeueBouncedPrompt(_ context.Context, _ string) error     { return nil }
func (m *MemoryStore) DeletePromptHistoryEntry(_ context.Context, _ string) error { return nil }
func (m *MemoryStore) ClaimPromptForSending(_ context.Context, _ string) (bool, error) {
	return true, nil // In-memory: always succeed (no concurrency in tests)
}

// SpecTask methods — minimal in-memory implementation. Earlier versions
// returned ErrNotFound for everything; the fork-and-pause path needs
// real CRUD because it re-points a SpecTask's PlanningSessionID at the
// child after a fork (see HelixAPIServer.repointSpecTasksToChild).
func (m *MemoryStore) GetSpecTask(_ context.Context, id string) (*types.SpecTask, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.specTasks[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *t
	return &cp, nil
}

// ListSpecTasks supports the filter shapes the fork path uses today —
// notably PlanningSessionID for the reverse lookup from session → task.
// Other filters are wired in as needed; everything not handled here is
// effectively "no filter".
func (m *MemoryStore) ListSpecTasks(_ context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*types.SpecTask, 0, len(m.specTasks))
	for _, t := range m.specTasks {
		if filters != nil && filters.ID != "" && t.ID != filters.ID {
			continue
		}
		if filters != nil && containsSpecTaskStatus(filters.ExcludeStatuses, t.Status) {
			continue
		}
		if filters != nil && filters.PlanningSessionID != "" && t.PlanningSessionID != filters.PlanningSessionID {
			continue
		}
		if filters != nil && filters.CreatedByOrgBot != "" && t.CreatedByOrgBot != filters.CreatedByOrgBot {
			continue
		}
		if filters != nil && filters.FilterProjectIDs && !containsString(filters.ProjectIDs, t.ProjectID) {
			continue
		}
		if filters != nil && filters.ExcludeDeletedProjects {
			if project := m.projects[t.ProjectID]; project != nil && project.DeletedAt.Valid {
				continue
			}
		}
		if filters != nil && filters.FilterParticipants {
			matchesParticipant := false
			for _, userID := range filters.ParticipantIDs {
				if t.AssigneeID == userID {
					matchesParticipant = true
					break
				}
			}
			if !matchesParticipant {
				continue
			}
		}
		if filters != nil && filters.PRMatch != nil {
			matched := false
			for _, repoPR := range t.RepoPullRequests {
				if repoPR.RepositoryID == filters.PRMatch.RepositoryID && repoPR.PRNumber == filters.PRMatch.PRNumber {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		cp := *t
		if filters != nil && filters.SortBy == "last_message" {
			for _, interaction := range m.interactions {
				if interaction.SessionID != t.PlanningSessionID {
					continue
				}
				if cp.LastMessageAt == nil || interaction.Created.After(*cp.LastMessageAt) {
					lastMessageAt := interaction.Created
					cp.LastMessageAt = &lastMessageAt
				}
			}
		}
		out = append(out, &cp)
	}
	if filters != nil && filters.SortBy == "last_message" {
		sort.Slice(out, func(a, b int) bool {
			left := out[a].CreatedAt
			if out[a].LastMessageAt != nil {
				left = *out[a].LastMessageAt
			}
			right := out[b].CreatedAt
			if out[b].LastMessageAt != nil {
				right = *out[b].LastMessageAt
			}
			if !left.Equal(right) {
				return left.After(right)
			}
			return out[a].ID > out[b].ID
		})
	}
	if filters != nil && filters.Offset > 0 {
		if filters.Offset >= len(out) {
			return []*types.SpecTask{}, nil
		}
		out = out[filters.Offset:]
	}
	if filters != nil && filters.Limit > 0 && len(out) > filters.Limit {
		out = out[:filters.Limit]
	}
	return out, nil
}

func containsSpecTaskStatus(statuses []types.SpecTaskStatus, status types.SpecTaskStatus) bool {
	for _, candidate := range statuses {
		if candidate == status {
			return true
		}
	}
	return false
}

func (m *MemoryStore) UpdateSpecTask(_ context.Context, task *types.SpecTask) error {
	if task == nil || task.ID == "" {
		return fmt.Errorf("task ID is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.specTasks[task.ID]; !ok {
		return store.ErrNotFound
	}
	cp := *task
	m.specTasks[task.ID] = &cp
	return nil
}

func (m *MemoryStore) UpdateSpecTaskFields(_ context.Context, taskID string, updates map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	task, ok := m.specTasks[taskID]
	if !ok {
		return store.ErrNotFound
	}
	for field, value := range updates {
		switch field {
		case "metadata":
			task.Metadata, _ = value.(map[string]interface{})
		case "requirements_spec":
			task.RequirementsSpec, _ = value.(string)
		case "technical_design":
			task.TechnicalDesign, _ = value.(string)
		case "implementation_plan":
			task.ImplementationPlan, _ = value.(string)
		case "name":
			task.Name, _ = value.(string)
		case "updated_at":
			task.UpdatedAt, _ = value.(time.Time)
		}
	}
	return nil
}

// SeedSpecTask is a test helper: install a SpecTask into the store
// without going through validation. Mirrors SeedApp / SeedSession.
func (m *MemoryStore) SeedSpecTask(task *types.SpecTask) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *task
	m.specTasks[task.ID] = &cp
}

// ListGitRepositories returns an empty list — the fork tests never seed
// repos and the pre-fork commit+push helper relies on this to no-op
// safely when there's no project (or no repos). If a future test needs
// real repos here, add a SeedGitRepository helper.
func (m *MemoryStore) ListGitRepositories(_ context.Context, _ *types.ListGitRepositoriesRequest) ([]*types.GitRepository, error) {
	return nil, nil
}

func (m *MemoryStore) TransitionSpecTaskStatus(_ context.Context, _ string, _ []types.SpecTaskStatus, _ types.SpecTaskStatus, _ map[string]any) (bool, error) {
	return false, nil
}

// SetPlanningSessionIDIfEmpty mirrors the postgres CAS — first caller wins, rest
// lose. No persistence; just a per-task atomic gate keyed by taskID so tests can
// exercise the race without a real DB.
func (m *MemoryStore) SetPlanningSessionIDIfEmpty(_ context.Context, taskID string, sessionID string) (bool, error) {
	if taskID == "" || sessionID == "" {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.planningSessionClaims == nil {
		m.planningSessionClaims = make(map[string]string)
	}
	if existing := m.planningSessionClaims[taskID]; existing != "" {
		return false, nil
	}
	m.planningSessionClaims[taskID] = sessionID
	return true, nil
}

func (m *MemoryStore) CreateSpecTaskWorkSession(_ context.Context, workSession *types.SpecTaskWorkSession) error {
	if workSession.SpecTaskID == "" {
		return fmt.Errorf("spec_task_id is required")
	}
	if workSession.HelixSessionID == "" {
		return fmt.Errorf("helix_session_id is required")
	}
	if workSession.ID == "" {
		workSession.ID = types.GenerateSpecTaskWorkSessionID()
	}
	if workSession.Phase == "" {
		workSession.Phase = types.SpecTaskPhaseImplementation
	}
	if workSession.Status == "" {
		workSession.Status = types.SpecTaskWorkSessionStatusPending
	}
	now := time.Now()
	workSession.CreatedAt = now
	workSession.UpdatedAt = now
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *workSession
	m.workSessions[workSession.ID] = &cp
	return nil
}

func (m *MemoryStore) GetSpecTaskWorkSessionByHelixSession(_ context.Context, helixSessionID string) (*types.SpecTaskWorkSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, workSession := range m.workSessions {
		if workSession.HelixSessionID == helixSessionID {
			cp := *workSession
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *MemoryStore) ListWorkSessionsBySpecTask(_ context.Context, specTaskID string, phase *types.SpecTaskPhase) ([]*types.SpecTaskWorkSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*types.SpecTaskWorkSession, 0)
	for _, workSession := range m.workSessions {
		if workSession.SpecTaskID != specTaskID || phase != nil && workSession.Phase != *phase {
			continue
		}
		cp := *workSession
		for _, zedThread := range m.zedThreads {
			if zedThread.WorkSessionID == workSession.ID {
				zedThreadCopy := *zedThread
				cp.ZedThread = &zedThreadCopy
				break
			}
		}
		result = append(result, &cp)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.Before(result[j].CreatedAt) })
	return result, nil
}

func (m *MemoryStore) CreateSpecTaskZedThread(_ context.Context, zedThread *types.SpecTaskZedThread) error {
	if zedThread.WorkSessionID == "" {
		return fmt.Errorf("work_session_id is required")
	}
	if zedThread.SpecTaskID == "" {
		return fmt.Errorf("spec_task_id is required")
	}
	if zedThread.ZedThreadID == "" {
		return fmt.Errorf("zed_thread_id is required")
	}
	if zedThread.ID == "" {
		zedThread.ID = types.GenerateSpecTaskZedThreadID()
	}
	if zedThread.Status == "" {
		zedThread.Status = types.SpecTaskZedStatusPending
	}
	now := time.Now()
	zedThread.CreatedAt = now
	zedThread.UpdatedAt = now
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *zedThread
	m.zedThreads[zedThread.ID] = &cp
	return nil
}

func (m *MemoryStore) GetSpecTaskZedThreadByZedThreadID(_ context.Context, zedThreadID string) (*types.SpecTaskZedThread, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, zedThread := range m.zedThreads {
		if zedThread.ZedThreadID != zedThreadID {
			continue
		}
		cp := *zedThread
		if workSession := m.workSessions[zedThread.WorkSessionID]; workSession != nil {
			workSessionCopy := *workSession
			cp.WorkSession = &workSessionCopy
		}
		return &cp, nil
	}
	return nil, store.ErrNotFound
}

func (m *MemoryStore) UpdateSpecTaskZedThread(_ context.Context, zedThread *types.SpecTaskZedThread) error {
	zedThread.UpdatedAt = time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *zedThread
	m.zedThreads[zedThread.ID] = &cp
	return nil
}

func (m *MemoryStore) GetSpecTaskExternalAgent(_ context.Context, _ string) (*types.SpecTaskExternalAgent, error) {
	return nil, store.ErrNotFound
}

func (m *MemoryStore) GetSpecTaskExternalAgentByID(_ context.Context, _ string) (*types.SpecTaskExternalAgent, error) {
	return nil, store.ErrNotFound
}

// GetUser: handlers call this to hydrate a project's owner; returning
// ErrNotFound lets them log a warn and continue rather than panic on
// the embedded nil store.Store.
func (m *MemoryStore) GetUser(_ context.Context, _ *store.GetUserQuery) (*types.User, error) {
	return nil, store.ErrNotFound
}

func (m *MemoryStore) GetApp(_ context.Context, id string) (*types.App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.apps[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *a
	return &cp, nil
}

// SeedApp inserts an app for tests (not part of store.Store).
func (m *MemoryStore) SeedApp(app *types.App) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *app
	m.apps[app.ID] = &cp
}

func (m *MemoryStore) UpdateApp(_ context.Context, app *types.App) (*types.App, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.apps[app.ID]; !ok {
		return nil, store.ErrNotFound
	}
	cp := *app
	cp.Updated = time.Now()
	m.apps[app.ID] = &cp
	return &cp, nil
}

func (m *MemoryStore) GetProject(_ context.Context, id string) (*types.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.projects[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *p
	return &cp, nil
}

// SeedProject inserts a project for tests (not part of store.Store).
func (m *MemoryStore) SeedProject(p *types.Project) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *p
	m.projects[p.ID] = &cp
}

func (m *MemoryStore) ListApps(_ context.Context, q *store.ListAppsQuery) ([]*types.App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*types.App, 0, len(m.apps))
	for _, a := range m.apps {
		if q != nil && q.OrganizationID != "" && a.OrganizationID != q.OrganizationID {
			continue
		}
		if q != nil && q.Owner != "" && a.Owner != q.Owner {
			continue
		}
		cp := *a
		out = append(out, &cp)
	}
	return out, nil
}

func (m *MemoryStore) ListProjects(_ context.Context, q *store.ListProjectsQuery) ([]*types.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if q.UserID == "" && q.OrganizationID == "" && !q.AllScopes {
		return []*types.Project{}, nil
	}
	out := make([]*types.Project, 0, len(m.projects))
	for _, p := range m.projects {
		if q.UserID != "" && p.UserID != q.UserID {
			continue
		}
		if q.OrganizationID != "" && p.OrganizationID != q.OrganizationID {
			continue
		}
		if q.OrganizationID == "" && !q.AllScopes && p.OrganizationID != "" {
			continue
		}
		cp := *p
		out = append(out, &cp)
	}
	return out, nil
}

func (m *MemoryStore) UpdateProject(_ context.Context, p *types.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[p.ID]; !ok {
		return store.ErrNotFound
	}
	cp := *p
	m.projects[p.ID] = &cp
	return nil
}

// --- Golden builds (golden_builds) ---

func goldenBuildKey(projectID, sandboxID string) string {
	return projectID + "/" + sandboxID
}

func (m *MemoryStore) ListGoldenBuilds(_ context.Context, q *store.ListGoldenBuildsQuery) ([]*types.SandboxCacheState, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*types.SandboxCacheState
	for _, b := range m.goldenBuilds {
		if q != nil {
			if q.ProjectID != "" && b.ProjectID != q.ProjectID {
				continue
			}
			if q.SandboxID != "" && b.SandboxID != q.SandboxID {
				continue
			}
			if q.ActiveOnly && !b.Active() {
				continue
			}
		}
		cp := *b
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return goldenBuildKey(out[i].ProjectID, out[i].SandboxID) < goldenBuildKey(out[j].ProjectID, out[j].SandboxID)
	})
	return out, nil
}

func (m *MemoryStore) GetGoldenBuild(_ context.Context, projectID, sandboxID string) (*types.SandboxCacheState, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.goldenBuilds[goldenBuildKey(projectID, sandboxID)]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *b
	return &cp, nil
}

func (m *MemoryStore) UpdateGoldenBuild(_ context.Context, projectID, sandboxID string, update func(*types.SandboxCacheState) bool) (*types.SandboxCacheState, error) {
	if projectID == "" || sandboxID == "" {
		return nil, fmt.Errorf("project ID and sandbox ID are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := goldenBuildKey(projectID, sandboxID)
	b, ok := m.goldenBuilds[key]
	if !ok {
		b = &types.SandboxCacheState{ProjectID: projectID, SandboxID: sandboxID, Status: types.GoldenBuildStatusNone, Updated: time.Now()}
		m.goldenBuilds[key] = b
	}
	cp := *b
	if update(&cp) {
		cp.Updated = time.Now()
		saved := cp
		m.goldenBuilds[key] = &saved
		return &cp, nil
	}
	out := *b
	return &out, nil
}

func (m *MemoryStore) DeleteGoldenBuilds(_ context.Context, projectID string) error {
	if projectID == "" {
		return fmt.Errorf("project ID is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, b := range m.goldenBuilds {
		if b.ProjectID == projectID {
			delete(m.goldenBuilds, key)
		}
	}
	return nil
}

// Zed settings override — always return "not found"
func (m *MemoryStore) GetZedSettingsOverride(_ context.Context, _ string) (*types.ZedSettingsOverride, error) {
	return nil, store.ErrNotFound
}

// FinishTriggerExecution — always return "not found".
//
// The shared chat failure handlers call this for every session; ordinary chat
// sessions have no linked trigger execution, and failRunningTriggerExecution
// already treats ErrNotFound as a no-op. Without this the embedded nil
// store.Store panicked on every chat_response_error, killing the sync
// connection mid-turn and turning any error-path test into a timeout.
func (m *MemoryStore) FinishTriggerExecution(_ context.Context, _ string, _ types.TriggerExecutionStatus, _ string) (*types.TriggerExecution, error) {
	return nil, store.ErrNotFound
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
