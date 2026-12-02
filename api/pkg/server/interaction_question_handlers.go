package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

const maxQuestionResponseBody = 64 * 1024

// respondToInteractionQuestion godoc
// @Summary Respond to an agent question
// @Description Sends answers to the agent question currently pending on an interaction
// @Tags interactions
// @Accept json
// @Produce json
// @Param interaction_id path string true "Interaction ID"
// @Param request_id path string true "Question request ID"
// @Param request body types.QuestionRespondRequest true "Question answers"
// @Success 200 {object} types.QuestionActionResponse
// @Router /api/v1/interactions/{interaction_id}/questions/{request_id}/respond [post]
// @Security BearerAuth
func (s *HelixAPIServer) respondToInteractionQuestion(w http.ResponseWriter, req *http.Request) (*types.QuestionActionResponse, *system.HTTPError) {
	interaction, question, response, httpErr := s.loadAuthorizedPendingQuestion(req)
	if httpErr != nil || response != nil {
		return response, httpErr
	}

	req.Body = http.MaxBytesReader(w, req.Body, maxQuestionResponseBody)
	var body types.QuestionRespondRequest
	decoder := json.NewDecoder(req.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return nil, system.NewHTTPError400("invalid question response")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, system.NewHTTPError400("invalid question response")
	}
	if err := validateQuestionAnswers(question, body.Answers); err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}
	return s.forwardQuestionAction(req, interaction, question, "answered", body.Answers,
		"agent is not available to receive the answer")
}

// cancelInteractionQuestion godoc
// @Summary Cancel an agent question
// @Description Cancels the agent question currently pending on an interaction
// @Tags interactions
// @Produce json
// @Param interaction_id path string true "Interaction ID"
// @Param request_id path string true "Question request ID"
// @Success 200 {object} types.QuestionActionResponse
// @Router /api/v1/interactions/{interaction_id}/questions/{request_id}/cancel [post]
// @Security BearerAuth
func (s *HelixAPIServer) cancelInteractionQuestion(_ http.ResponseWriter, req *http.Request) (*types.QuestionActionResponse, *system.HTTPError) {
	interaction, question, response, httpErr := s.loadAuthorizedPendingQuestion(req)
	if httpErr != nil || response != nil {
		return response, httpErr
	}
	return s.forwardQuestionAction(req, interaction, question, "cancelled", nil,
		"agent is not available to cancel the question")
}

// forwardQuestionAction records who submitted this answer or cancel, then
// forwards it to the agent with the submission's nonce. Only a resolution
// that echoes the nonce and the submitted outcome is attributed to the caller
// (QuestionSubmission.Answerer). The caller is derived from the credential;
// nothing in the request body can set it. The submission is compare-and-set,
// so a second action in flight (this replica, another replica, or after a
// restart) gets 409, and it is withdrawn again if forwarding fails so a later
// action in the agent's own UI is never credited to this caller.
func (s *HelixAPIServer) forwardQuestionAction(
	req *http.Request,
	interaction *types.Interaction,
	question *types.PendingQuestion,
	outcome string,
	answers map[string]string,
	unavailable string,
) (*types.QuestionActionResponse, *system.HTTPError) {
	ctx := req.Context()
	by, err := requestTurnProvenance(ctx, getRequestUser(req))
	if err != nil {
		return nil, system.NewHTTPError403("this credential cannot answer agent questions")
	}
	if err := s.submitQuestionAction(ctx, interaction, question.RequestID, outcome, answers, by); err != nil {
		switch {
		case errors.Is(err, errQuestionActionInFlight):
			return nil, system.NewHTTPError409(questionActionInFlight)
		case errors.Is(err, errQuestionActionUndelivered):
			return nil, system.NewHTTPError409(unavailable)
		case errors.Is(err, errQuestionActionNotRecorded):
			return nil, system.NewHTTPError500("failed to record question response")
		default:
			return nil, system.NewHTTPError500("failed to withdraw the undelivered question response")
		}
	}
	return &types.QuestionActionResponse{Status: "accepted"}, nil
}

var (
	errQuestionActionInFlight    = errors.New(questionActionInFlight)
	errQuestionActionNotRecorded = errors.New("failed to record question response")
	errQuestionActionUndelivered = errors.New("agent did not receive the question response")
)

// submitQuestionAction records a submission for the pending question and
// sends it to the agent. The submission is compare-and-set, so a second
// action in flight gets errQuestionActionInFlight; it is withdrawn again if
// the send fails, so a later action in the agent's own UI is never credited
// to by.
func (s *HelixAPIServer) submitQuestionAction(
	ctx context.Context,
	interaction *types.Interaction,
	requestID string,
	outcome string,
	answers map[string]string,
	by types.TurnProvenance,
) error {
	if !s.beginQuestionAction(interaction.ID, requestID) {
		return errQuestionActionInFlight
	}

	submission := types.QuestionSubmission{
		ID:          system.GenerateUUID(),
		RequestID:   requestID,
		Outcome:     outcome,
		Answers:     answers,
		By:          by,
		SubmittedAt: time.Now(),
	}
	// The submission write and its withdrawal run detached from the caller:
	// a client that disconnects mid-way must not leave a recorded submission
	// behind that was never delivered (it would credit this caller for what
	// someone later does in the agent's own UI).
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	recorded, err := s.Store.RecordInteractionQuestionSubmission(storeCtx, interaction.ID, interaction.GenerationID, requestID, submission)
	if err != nil {
		s.finishQuestionAction(interaction.ID, requestID)
		return fmt.Errorf("%w: %v", errQuestionActionNotRecorded, err)
	}
	if !recorded {
		s.finishQuestionAction(interaction.ID, requestID)
		return errQuestionActionInFlight
	}

	if err := s.sendCommandToExternalAgent(interaction.SessionID, questionCommand(&submission)); err != nil {
		clearErr := s.Store.ClearInteractionQuestionSubmission(storeCtx, interaction.ID, interaction.GenerationID, requestID, submission.ID)
		s.finishQuestionAction(interaction.ID, requestID)
		if clearErr != nil {
			return fmt.Errorf("withdraw undelivered question response: %w", clearErr)
		}
		return fmt.Errorf("%w: %v", errQuestionActionUndelivered, err)
	}
	return nil
}

const questionActionInFlight = "question is no longer pending or already has a response in flight"

// questionCommand is the agent command that delivers an API submission. The
// question replay path resends the same command, nonce included.
func questionCommand(submission *types.QuestionSubmission) types.ExternalAgentCommand {
	data := map[string]interface{}{
		"request_id":    submission.RequestID,
		"submission_id": submission.ID,
	}
	if submission.Outcome == "cancelled" {
		return types.ExternalAgentCommand{Type: "cancel_question", Data: data}
	}
	data["answers"] = submission.Answers
	return types.ExternalAgentCommand{Type: "respond_question", Data: data}
}

func questionActionKey(interactionID, requestID string) string {
	return interactionID + "\x00" + requestID
}

func (s *HelixAPIServer) beginQuestionAction(interactionID, requestID string) bool {
	_, loaded := s.pendingQuestionActions.LoadOrStore(
		questionActionKey(interactionID, requestID),
		struct{}{},
	)
	return !loaded
}

func (s *HelixAPIServer) finishQuestionAction(interactionID, requestID string) {
	s.pendingQuestionActions.Delete(questionActionKey(interactionID, requestID))
}

func (s *HelixAPIServer) loadAuthorizedPendingQuestion(req *http.Request) (*types.Interaction, *types.PendingQuestion, *types.QuestionActionResponse, *system.HTTPError) {
	ctx := req.Context()
	interactionID := mux.Vars(req)["interaction_id"]
	requestID := mux.Vars(req)["request_id"]
	interaction, err := s.Store.GetInteraction(ctx, interactionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, nil, system.NewHTTPError404("interaction not found")
		}
		return nil, nil, nil, system.NewHTTPError500("failed to load interaction")
	}
	session, err := s.Store.GetSession(ctx, interaction.SessionID)
	if err != nil {
		return nil, nil, nil, system.NewHTTPError500("failed to load session")
	}
	if err := s.authorizeUserToSession(ctx, getRequestUser(req), session, types.ActionUpdate); err != nil {
		return nil, nil, nil, system.NewHTTPError403("you are not allowed to answer this question")
	}
	if interaction.PendingQuestion != nil && interaction.PendingQuestion.RequestID == requestID {
		return interaction, interaction.PendingQuestion, nil, nil
	}
	for _, resolved := range interaction.QuestionHistory {
		if resolved.RequestID == requestID {
			return nil, nil, &types.QuestionActionResponse{Status: "resolved"}, nil
		}
	}
	return nil, nil, nil, system.NewHTTPError409("question is no longer pending")
}

func validateQuestionAnswers(question *types.PendingQuestion, answers map[string]string) error {
	if len(answers) != len(question.Questions) {
		return errors.New("an answer is required for every question")
	}
	questions := make(map[string]types.UserQuestion, len(question.Questions))
	for _, item := range question.Questions {
		questions[item.ID] = item
	}
	for id, answer := range answers {
		item, ok := questions[id]
		if !ok {
			return fmt.Errorf("unknown question id %q", id)
		}
		if strings.TrimSpace(answer) == "" {
			return fmt.Errorf("answer for question %q is required", id)
		}
		if strings.ContainsRune(answer, '\x00') {
			return fmt.Errorf("answer for question %q contains an invalid null character", id)
		}
		if len(answer) > maxAgentQuestionText {
			return fmt.Errorf("answer for question %q is too long", id)
		}
		if !item.AllowCustomAnswer && !answerMatchesQuestionOptions(item, answer) {
			return fmt.Errorf("answer for question %q is not an available option", id)
		}
	}
	return nil
}

func answerMatchesQuestionOptions(question types.UserQuestion, answer string) bool {
	allowed := make(map[string]struct{}, len(question.Options))
	for _, option := range question.Options {
		allowed[option.Label] = struct{}{}
	}
	answers := []string{answer}
	if question.MultiSelect {
		answers = strings.Split(answer, "\n")
	}
	for _, value := range answers {
		if _, ok := allowed[value]; !ok {
			return false
		}
	}
	return true
}
