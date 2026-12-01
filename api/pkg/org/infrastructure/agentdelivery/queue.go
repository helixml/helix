package agentdelivery

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/helixml/helix/api/pkg/org/domain/activation"
	"github.com/helixml/helix/api/pkg/org/domain/orgchart"
	"github.com/helixml/helix/api/pkg/pubsub"
)

const (
	streamName                     = "HELIX_ORG_AGENT_ACTIVATIONS"
	subjectPrefix                  = "helix-org.agent-activations"
	maxRetryDelay                  = 30 * time.Minute
	agentDeliveryAckWait           = time.Minute
	agentDeliveryHeartbeatInterval = 20 * time.Second
	// maxDeliveryAttempts bounds how long one failing delivery may hold its
	// agent's single-slot FIFO. Backoff doubles from 1s, so the last attempt
	// lands roughly 35 minutes after the first; then the delivery is
	// abandoned and the deliveries queued behind it run.
	maxDeliveryAttempts = 12
)

type envelope struct {
	OrganizationID string             `json:"organization_id"`
	AgentID        orgchart.NodeID    `json:"agent_id"`
	Trigger        activation.Trigger `json:"trigger"`
}

// Queue persists one message per agent activation. Each agent has a durable
// pull consumer with one outstanding message, preserving FIFO independently
// of every other agent.
type Queue struct {
	ctx     context.Context
	cancel  context.CancelFunc
	pubsub  pubsub.DurablePubSub
	spawn   activation.Spawn
	logger  *slog.Logger
	mu      sync.Mutex
	active  map[string]struct{}
	removed map[string]struct{}
	publish map[string]*sync.Mutex
	running map[string]*inflight
	// maxAttempts is maxDeliveryAttempts; tests shorten it.
	maxAttempts uint64
	// ackWait and heartbeatInterval are shortened by recovery tests.
	ackWait           time.Duration
	heartbeatInterval time.Duration
}

// inflight is the activation a consumer is currently running.
type inflight struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// maxInflightStopWait bounds how long removing an agent waits for its running
// activation to observe cancellation.
const maxInflightStopWait = 30 * time.Second

func New(ctx context.Context, provider pubsub.DurablePubSub, spawn activation.Spawn, logger *slog.Logger) (*Queue, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if err := provider.EnsurePersistentStream(ctx, streamName, []string{subjectPrefix + ".>"}); err != nil {
		return nil, err
	}
	queueCtx, cancel := context.WithCancel(ctx)
	return &Queue{ctx: queueCtx, cancel: cancel, pubsub: provider, spawn: spawn, logger: logger, active: map[string]struct{}{}, removed: map[string]struct{}{}, publish: map[string]*sync.Mutex{}, running: map[string]*inflight{}, maxAttempts: maxDeliveryAttempts, ackWait: agentDeliveryAckWait, heartbeatInterval: agentDeliveryHeartbeatInterval}, nil
}

func (q *Queue) Close() { q.cancel() }

// Start resumes every durable agent consumer left by an earlier API process.
func (q *Queue) Start() error {
	consumers, err := q.pubsub.ListDurableConsumers(q.ctx, streamName)
	if err != nil {
		return err
	}
	for _, consumer := range consumers {
		if err := q.consume(consumer.Name, consumer.Subject); err != nil {
			return err
		}
	}
	return nil
}

func (q *Queue) Enqueue(orgID string, agentID orgchart.NodeID, trigger activation.Trigger) {
	if q.spawn == nil {
		return
	}
	subject := subjectFor(orgID, agentID)
	name := consumerName(orgID, agentID)
	lock := q.publishLock(name)
	lock.Lock()
	defer lock.Unlock()
	q.mu.Lock()
	_, removed := q.removed[name]
	q.mu.Unlock()
	if removed {
		return
	}
	if err := q.consume(name, subject); err != nil {
		q.logger.Error("agent delivery: consume", "agent", agentID, "err", err)
		return
	}
	payload, err := json.Marshal(envelope{OrganizationID: orgID, AgentID: agentID, Trigger: trigger})
	if err != nil {
		q.logger.Error("agent delivery: marshal", "agent", agentID, "err", err)
		return
	}
	if err := q.pubsub.PublishDurable(q.ctx, streamName, subject, payload); err != nil {
		q.logger.Error("agent delivery: publish", "agent", agentID, "err", err)
	}
}

func (q *Queue) CleanupAgent(ctx context.Context, orgID string, agentID orgchart.NodeID) error {
	name := consumerName(orgID, agentID)
	if err := q.removeAgent(ctx, orgID, agentID, name); err != nil {
		return err
	}
	// Wait outside the publish lock: Enqueue for a removed agent returns at
	// once, and must not stall the dispatcher behind this wait.
	if err := q.stopInflight(ctx, name); err != nil {
		q.mu.Lock()
		delete(q.removed, name)
		q.mu.Unlock()
		return err
	}
	return nil
}

func (q *Queue) removeAgent(ctx context.Context, orgID string, agentID orgchart.NodeID, name string) error {
	lock := q.publishLock(name)
	lock.Lock()
	defer lock.Unlock()

	q.mu.Lock()
	q.removed[name] = struct{}{}
	q.mu.Unlock()
	if err := q.pubsub.DeleteDurableConsumer(ctx, streamName, name); err != nil {
		q.mu.Lock()
		delete(q.removed, name)
		q.mu.Unlock()
		return err
	}
	q.mu.Lock()
	delete(q.active, name)
	q.mu.Unlock()
	if err := q.pubsub.PurgeDurableSubject(ctx, streamName, subjectFor(orgID, agentID)); err != nil {
		q.mu.Lock()
		delete(q.removed, name)
		q.mu.Unlock()
		return err
	}
	return nil
}

// CancelOutstanding discards queued and in-flight deliveries without marking
// the agent removed, so Restart can enqueue a clean activation immediately.
func (q *Queue) CancelOutstanding(ctx context.Context, orgID string, agentID orgchart.NodeID) error {
	name := consumerName(orgID, agentID)
	lock := q.publishLock(name)
	lock.Lock()
	defer lock.Unlock()

	if err := q.pubsub.DeleteDurableConsumer(ctx, streamName, name); err != nil {
		return err
	}
	q.mu.Lock()
	delete(q.active, name)
	q.mu.Unlock()
	if err := q.pubsub.PurgeDurableSubject(ctx, streamName, subjectFor(orgID, agentID)); err != nil {
		return err
	}
	return q.stopInflight(ctx, name)
}

// stopInflight cancels the agent's running activation and waits for it to
// return, so nothing it does outlives a delete or restart of the agent.
func (q *Queue) stopInflight(ctx context.Context, name string) error {
	q.mu.Lock()
	run := q.running[name]
	q.mu.Unlock()
	if run == nil {
		return nil
	}
	run.cancel()
	timer := time.NewTimer(maxInflightStopWait)
	defer timer.Stop()
	select {
	case <-run.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for running activation of %s: %w", name, ctx.Err())
	case <-timer.C:
		return fmt.Errorf("running activation of %s did not stop within %s", name, maxInflightStopWait)
	}
}

// PrepareNewAgent discards any consumer, queued delivery or running activation
// still keyed by a newly created agent's id, then clears its removed mark.
// Ids are reusable (HelixOS derives them from slugs), and an earlier
// incarnation's work replayed against the new session fails forever while
// blocking the agent's one-at-a-time consumer.
func (q *Queue) PrepareNewAgent(ctx context.Context, orgID string, agentID orgchart.NodeID) error {
	if err := q.CancelOutstanding(ctx, orgID, agentID); err != nil {
		return err
	}
	q.RestoreAgent(orgID, agentID)
	return nil
}

func (q *Queue) RestoreAgent(orgID string, agentID orgchart.NodeID) {
	name := consumerName(orgID, agentID)
	lock := q.publishLock(name)
	lock.Lock()
	defer lock.Unlock()
	q.mu.Lock()
	delete(q.removed, name)
	q.mu.Unlock()
}

func (q *Queue) publishLock(name string) *sync.Mutex {
	q.mu.Lock()
	defer q.mu.Unlock()
	if lock, ok := q.publish[name]; ok {
		return lock
	}
	lock := &sync.Mutex{}
	q.publish[name] = lock
	return lock
}

func (q *Queue) consume(name, subject string) error {
	q.mu.Lock()
	if _, ok := q.active[name]; ok {
		q.mu.Unlock()
		return nil
	}
	q.active[name] = struct{}{}
	q.mu.Unlock()

	_, err := q.pubsub.ConsumeDurable(q.ctx, streamName, name, subject, q.ackWait, func(msg *pubsub.Message) error {
		q.handle(msg)
		return nil
	})
	if err != nil {
		q.mu.Lock()
		delete(q.active, name)
		q.mu.Unlock()
		return err
	}
	return nil
}

func (q *Queue) handle(msg *pubsub.Message) {
	var delivery envelope
	if err := json.Unmarshal(msg.Data, &delivery); err != nil {
		// Redelivery cannot change the bytes, so retrying would only hold
		// the agent's single-slot FIFO.
		q.logger.Error("agent delivery: dropping undecodable delivery", "sequence", msg.Sequence, "err", err)
		if ackErr := msg.Ack(); ackErr != nil {
			q.logger.Error("agent delivery: ack undecodable delivery", "err", ackErr)
		}
		return
	}
	if msg.Sequence == 0 {
		q.retryOrAbandon(msg, delivery, errors.New("missing stream sequence"))
		return
	}
	delivery.Trigger.DeliveryID = fmt.Sprintf("%s/%d", streamName, msg.Sequence)
	name := consumerName(delivery.OrganizationID, delivery.AgentID)
	spawnCtx, cancel := context.WithCancel(context.Background())
	run := &inflight{cancel: cancel, done: make(chan struct{})}
	q.mu.Lock()
	_, removed := q.removed[name]
	_, running := q.running[name]
	if !removed && !running {
		q.running[name] = run
	}
	q.mu.Unlock()
	if removed {
		// Delivered just before the agent was removed; its cleanup did not
		// see this activation, so it must not start.
		cancel()
		return
	}
	if running {
		cancel()
		if err := msg.NakWithDelay(10 * time.Second); err != nil {
			q.logger.Error("agent delivery: defer concurrent redelivery", "agent", delivery.AgentID, "delivery_id", delivery.Trigger.DeliveryID, "err", err)
		}
		return
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(q.heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := msg.InProgress(); err != nil {
					q.logger.Error("agent delivery: heartbeat", "agent", delivery.AgentID, "delivery_id", delivery.Trigger.DeliveryID, "err", err)
				}
			case <-done:
				return
			}
		}
	}()
	err := q.spawn(spawnCtx, delivery.OrganizationID, delivery.AgentID, []activation.Trigger{delivery.Trigger})
	cancelled := spawnCtx.Err() != nil
	q.mu.Lock()
	if q.running[name] == run {
		delete(q.running, name)
	}
	q.mu.Unlock()
	cancel()
	close(run.done)
	close(done)
	if cancelled {
		// The agent was removed or restarted; its consumer and queued
		// deliveries are already gone.
		q.logger.Info("agent delivery: activation cancelled", "agent", delivery.AgentID)
		return
	}
	if err != nil {
		q.logger.Warn("agent delivery: activation failed", "agent", delivery.AgentID, "err", err)
		if errors.Is(err, activation.ErrNonRetryable) {
			if ackErr := msg.Ack(); ackErr != nil {
				q.logger.Error("agent delivery: ack terminal failure", "agent", delivery.AgentID, "err", ackErr)
			}
			return
		}
		q.retryOrAbandon(msg, delivery, err)
		return
	}
	if err := msg.Ack(); err != nil {
		q.logger.Error("agent delivery: ack", "agent", delivery.AgentID, "err", err)
	}
}

// retryOrAbandon schedules a retry with backoff, or acks the delivery once it
// has used maxAttempts so the deliveries queued behind it can run.
func (q *Queue) retryOrAbandon(msg *pubsub.Message, delivery envelope, err error) {
	if msg.NumDelivered >= q.maxAttempts {
		q.logger.Error("agent delivery: abandoning activation after repeated failures",
			"org_id", delivery.OrganizationID, "agent", delivery.AgentID,
			"trigger_kind", delivery.Trigger.Kind, "delivery_id", delivery.Trigger.DeliveryID,
			"attempts", msg.NumDelivered, "err", err)
		if ackErr := msg.Ack(); ackErr != nil {
			q.logger.Error("agent delivery: ack abandoned delivery", "agent", delivery.AgentID, "err", ackErr)
		}
		return
	}
	_ = msg.NakWithDelay(retryDelay(msg.NumDelivered))
}

func retryDelay(numDelivered uint64) time.Duration {
	delay := time.Second
	for delivered := uint64(1); delivered < numDelivered && delay < maxRetryDelay; delivered++ {
		delay *= 2
	}
	if delay > maxRetryDelay {
		return maxRetryDelay
	}
	return delay
}

func subjectFor(orgID string, agentID orgchart.NodeID) string {
	encode := base64.RawURLEncoding.EncodeToString
	return subjectPrefix + "." + encode([]byte(orgID)) + "." + encode([]byte(agentID))
}

func consumerName(orgID string, agentID orgchart.NodeID) string {
	sum := sha256.Sum256([]byte(orgID + "\x00" + string(agentID)))
	return "helix-org-agent-" + hex.EncodeToString(sum[:16])
}
