package agentdelivery

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/org/domain/activation"
	"github.com/helixml/helix/api/pkg/org/domain/orgchart"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/stretchr/testify/require"
)

func TestQueueRetriesFailedActivation(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	var mu sync.Mutex
	attempts := 0
	deliveryIDs := make([]string, 0, 2)
	completed := make(chan struct{})
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		deliveryIDs = append(deliveryIDs, triggers[0].DeliveryID)
		if attempts == 1 {
			return errors.New("transient")
		}
		close(completed)
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "e-1"})
	select {
	case <-completed:
	case <-time.After(5 * time.Second):
		t.Fatal("activation was not retried")
	}

	mu.Lock()
	require.Equal(t, 2, attempts)
	require.NotEmpty(t, deliveryIDs[0])
	require.Equal(t, deliveryIDs[0], deliveryIDs[1])
	mu.Unlock()
}

func TestQueueAssignsDistinctDeliveryIDsToSeparatePublications(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	deliveryIDs := make(chan string, 2)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		deliveryIDs <- triggers[0].DeliveryID
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	trigger := activation.Trigger{Kind: activation.TriggerEvent, EventID: "same-event"}
	q.Enqueue("org-test", "agent-a", trigger)
	q.Enqueue("org-test", "agent-a", trigger)

	receive := func() string {
		select {
		case id := <-deliveryIDs:
			return id
		case <-time.After(5 * time.Second):
			t.Fatal("activation was not delivered")
			return ""
		}
	}
	first := receive()
	second := receive()
	require.NotEmpty(t, first)
	require.NotEmpty(t, second)
	require.NotEqual(t, first, second)
}

func TestQueueDoesNotRetryNonRetryableActivation(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	seen := make(chan string, 2)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		seen <- triggers[0].EventID
		if triggers[0].EventID == "terminal" {
			return fmt.Errorf("provider balance: %w", activation.ErrNonRetryable)
		}
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "terminal"})
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "next"})
	require.Equal(t, "terminal", <-seen)
	select {
	case got := <-seen:
		require.Equal(t, "next", got)
	case <-time.After(2 * time.Second):
		t.Fatal("next activation remained blocked behind non-retryable failure")
	}
}

func TestRetryDelay(t *testing.T) {
	require.Equal(t, time.Second, retryDelay(1))
	require.Equal(t, 2*time.Second, retryDelay(2))
	require.Equal(t, 30*time.Minute, retryDelay(12))
	require.Equal(t, 30*time.Minute, retryDelay(^uint64(0)))
}

func TestQueueFansOutPerAgent(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	seen := make(chan string, 2)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, agentID orgchart.NodeID, _ []activation.Trigger) error {
		seen <- string(agentID)
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	trigger := activation.Trigger{Kind: activation.TriggerEvent, EventID: "e-1"}
	q.Enqueue("org-test", "agent-a", trigger)
	q.Enqueue("org-test", "agent-b", trigger)

	got := map[string]bool{}
	for range 2 {
		select {
		case id := <-seen:
			got[id] = true
		case <-time.After(5 * time.Second):
			t.Fatal("one of the subscribed agents did not activate")
		}
	}
	require.Equal(t, map[string]bool{"agent-a": true, "agent-b": true}, got)
}

func TestQueueCleanupAgentRemovesConsumerAndPendingMessages(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	seen := make(chan string, 1)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		seen <- triggers[0].EventID
		return errors.New("retry")
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "old"})
	require.Equal(t, "old", <-seen)
	require.NoError(t, q.CleanupAgent(context.Background(), "org-test", "agent-a"))

	consumers, err := n.ListDurableConsumers(context.Background(), streamName)
	require.NoError(t, err)
	require.Empty(t, consumers)
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "ignored"})
	consumers, err = n.ListDurableConsumers(context.Background(), streamName)
	require.NoError(t, err)
	require.Empty(t, consumers)

	received := make(chan string, 1)
	sub, err := n.ConsumeDurable(context.Background(), streamName, "probe", subjectFor("org-test", "agent-a"), time.Second, func(msg *pubsub.Message) error {
		received <- string(msg.Data)
		return msg.Ack()
	})
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, n.PublishDurable(context.Background(), streamName, subjectFor("org-test", "agent-a"), []byte("new")))
	require.Equal(t, "new", <-received)
	require.NoError(t, sub.Unsubscribe())
	require.NoError(t, n.DeleteDurableConsumer(context.Background(), streamName, "probe"))
	require.NoError(t, n.PurgeDurableSubject(context.Background(), streamName, subjectFor("org-test", "agent-a")))

	q.RestoreAgent("org-test", "agent-a")
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerHire, EventID: "recreated"})
	require.Equal(t, "recreated", <-seen)
}

func TestQueueCancelOutstandingAllowsFreshActivation(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	seen := make(chan string, 2)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		seen <- triggers[0].EventID
		if triggers[0].EventID == "old" {
			return errors.New("unconfigured")
		}
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "old"})
	require.Equal(t, "old", <-seen)
	require.NoError(t, q.CancelOutstanding(context.Background(), "org-test", "agent-a"))

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerManual, EventID: "fresh"})
	select {
	case got := <-seen:
		require.Equal(t, "fresh", got)
	case <-time.After(5 * time.Second):
		t.Fatal("fresh activation remained blocked behind cancelled delivery")
	}
}

// A bot re-created under a reused id must not inherit work its earlier
// incarnation left queued: the stale delivery fails forever and, with one
// delivery in flight per agent, blocks the new hire behind it.
func TestQueuePrepareNewAgentClearsUndeletedStaleWork(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	seen := make(chan string, 16)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		seen <- triggers[0].EventID
		if triggers[0].EventID == "old-hire" {
			return errors.New("interaction delivery ID conflicts with another message")
		}
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerHire, EventID: "old-hire"})
	require.Equal(t, "old-hire", <-seen)

	require.NoError(t, q.PrepareNewAgent(context.Background(), "org-test", "agent-a"))
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerHire, EventID: "new-hire"})

	select {
	case got := <-seen:
		require.Equal(t, "new-hire", got)
	case <-time.After(5 * time.Second):
		t.Fatal("new hire stayed blocked behind the stale delivery")
	}
	select {
	case got := <-seen:
		t.Fatalf("stale delivery was replayed: %s", got)
	case <-time.After(3 * time.Second):
	}
}

func TestQueueCleanupAgentCancelsRunningActivation(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	started := make(chan struct{})
	exited := make(chan struct{})
	q, err := New(context.Background(), n, func(ctx context.Context, _ string, _ orgchart.NodeID, _ []activation.Trigger) error {
		close(started)
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "e-1"})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not start")
	}

	require.NoError(t, q.CleanupAgent(context.Background(), "org-test", "agent-a"))
	select {
	case <-exited:
	default:
		t.Fatal("CleanupAgent returned before the running activation exited")
	}
}

func TestQueueCancelOutstandingCancelsRunningActivation(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	started := make(chan struct{}, 2)
	exited := make(chan struct{}, 2)
	q, err := New(context.Background(), n, func(ctx context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		started <- struct{}{}
		if triggers[0].EventID == "e-restart" {
			return nil
		}
		<-ctx.Done()
		exited <- struct{}{}
		return ctx.Err()
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "e-1"})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not start")
	}
	require.NoError(t, q.CancelOutstanding(context.Background(), "org-test", "agent-a"))
	select {
	case <-exited:
	default:
		t.Fatal("CancelOutstanding returned before the running activation exited")
	}

	// A restart enqueues a fresh activation right after; it must still run.
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "e-restart"})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("activation after restart did not start")
	}
}

func TestQueueAbandonsDeliveryThatKeepsFailingSoLaterDeliveriesRun(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	var mu sync.Mutex
	poisonAttempts := 0
	ran := make(chan string, 1)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		if triggers[0].EventID == "poison" {
			mu.Lock()
			poisonAttempts++
			mu.Unlock()
			return errors.New("session error: the agent did not come online")
		}
		ran <- triggers[0].EventID
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()
	q.maxAttempts = 2

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "poison"})
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "hourly"})

	select {
	case id := <-ran:
		require.Equal(t, "hourly", id)
	case <-time.After(10 * time.Second):
		t.Fatal("a delivery queued behind a failing one never ran")
	}
	mu.Lock()
	require.Equal(t, 2, poisonAttempts)
	mu.Unlock()
}

func TestQueueDropsUndecodableDeliverySoLaterDeliveriesRun(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	ran := make(chan string, 1)
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		ran <- triggers[0].EventID
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()

	require.NoError(t, q.consume(consumerName("org-test", "agent-a"), subjectFor("org-test", "agent-a")))
	require.NoError(t, n.PublishDurable(context.Background(), streamName, subjectFor("org-test", "agent-a"), []byte("not json")))
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "hourly"})

	select {
	case id := <-ran:
		require.Equal(t, "hourly", id)
	case <-time.After(3 * time.Second):
		t.Fatal("an undecodable delivery blocked the agent's queue")
	}
}

func TestQueueStartRedeliversInterruptedActivationBeforeNextDelivery(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	started := make(chan activation.Trigger, 1)
	q, err := New(context.Background(), n, func(ctx context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		started <- triggers[0]
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	require.NoError(t, err)
	require.Equal(t, time.Minute, q.ackWait)
	require.Equal(t, 20*time.Second, q.heartbeatInterval)
	q.ackWait = 30 * time.Minute
	q.heartbeatInterval = 10 * time.Minute

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "interrupted"})
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "next"})
	var interrupted activation.Trigger
	select {
	case interrupted = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted activation did not start")
	}
	require.NoError(t, q.stopInflight(context.Background(), consumerName("org-test", "agent-a")))
	q.Close()

	resumed := make(chan activation.Trigger, 2)
	q, err = New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		resumed <- triggers[0]
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()
	q.ackWait = 200 * time.Millisecond
	q.heartbeatInterval = 50 * time.Millisecond
	require.NoError(t, q.Start())

	select {
	case trigger := <-resumed:
		require.Equal(t, "interrupted", trigger.EventID)
		require.Equal(t, interrupted.DeliveryID, trigger.DeliveryID)
	case <-time.After(2 * time.Second):
		t.Fatal("interrupted activation was not redelivered")
	}
	select {
	case trigger := <-resumed:
		require.Equal(t, "next", trigger.EventID)
		require.NotEqual(t, interrupted.DeliveryID, trigger.DeliveryID)
	case <-time.After(2 * time.Second):
		t.Fatal("next activation remained blocked after redelivery was acknowledged")
	}
}

func TestQueueHeartbeatRenewsAckDeadline(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseActivation := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseActivation()
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, _ []activation.Trigger) error {
		close(started)
		<-release
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()
	q.ackWait = 150 * time.Millisecond
	q.heartbeatInterval = 30 * time.Millisecond

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "long-running"})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not start")
	}

	redelivered := make(chan struct{}, 1)
	resumed, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, _ []activation.Trigger) error {
		redelivered <- struct{}{}
		return nil
	}, nil)
	require.NoError(t, err)
	defer resumed.Close()
	resumed.ackWait = 150 * time.Millisecond
	resumed.heartbeatInterval = 30 * time.Millisecond
	require.NoError(t, resumed.Start())

	select {
	case <-redelivered:
		t.Fatal("active activation was redelivered despite heartbeats")
	case <-time.After(500 * time.Millisecond):
	}
	releaseActivation()
}

func TestQueueDeduplicatesConcurrentRedelivery(t *testing.T) {
	n, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	defer n.Close()

	started := make(chan string, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseActivation := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseActivation()
	q, err := New(context.Background(), n, func(_ context.Context, _ string, _ orgchart.NodeID, triggers []activation.Trigger) error {
		started <- triggers[0].EventID
		if triggers[0].EventID == "first" {
			<-release
		}
		return nil
	}, nil)
	require.NoError(t, err)
	defer q.Close()
	q.ackWait = 100 * time.Millisecond
	q.heartbeatInterval = time.Hour

	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "first"})
	q.Enqueue("org-test", "agent-a", activation.Trigger{Kind: activation.TriggerEvent, EventID: "next"})
	require.Equal(t, "first", <-started)

	name := consumerName("org-test", "agent-a")
	q.mu.Lock()
	original := q.running[name]
	q.mu.Unlock()
	require.NotNil(t, original)

	redelivered := make(chan uint64, 4)
	sub, err := n.ConsumeDurable(context.Background(), streamName, name, subjectFor("org-test", "agent-a"), q.ackWait, func(msg *pubsub.Message) error {
		if msg.NumDelivered > 1 {
			select {
			case redelivered <- msg.NumDelivered:
			default:
			}
		}
		q.handle(msg)
		return nil
	})
	require.NoError(t, err)
	defer sub.Unsubscribe()

	select {
	case attempt := <-redelivered:
		require.Equal(t, uint64(2), attempt)
	case <-time.After(2 * time.Second):
		t.Fatal("delivery did not expire while the first activation was running")
	}
	select {
	case attempt := <-redelivered:
		require.Equal(t, uint64(3), attempt)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("concurrent handler changed the delivery's acknowledgement deadline")
	}
	select {
	case eventID := <-started:
		t.Fatalf("redelivery started a concurrent activation: %s", eventID)
	case <-time.After(200 * time.Millisecond):
	}
	q.mu.Lock()
	current := q.running[name]
	q.mu.Unlock()
	require.Same(t, original, current)

	releaseActivation()
	select {
	case eventID := <-started:
		require.Equal(t, "next", eventID)
	case <-time.After(2 * time.Second):
		t.Fatal("next activation remained blocked after the original completed")
	}
}
