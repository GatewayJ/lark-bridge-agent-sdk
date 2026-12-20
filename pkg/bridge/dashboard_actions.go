package bridge

import (
	"context"
	"sync"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/intake"
)

// One worker per active card preserves callback order without waiting for
// network I/O in the Feishu acknowledgement path. Only event IDs survive
// completion; never cache submitted form values or credentials.
type dashboardActions struct {
	mu      sync.Mutex
	pending map[string][]dashboardAction
	recent  [512]string
	next    int
}

type dashboardAction struct {
	input CardActionDispatchInput
	at    time.Time
}

func (q *dashboardActions) enqueue(action dashboardAction) (start bool, full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	id := action.input.MessageID
	event := action.input.EventID
	if event != "" {
		for _, seen := range q.recent {
			if event == seen {
				return false, false
			}
		}
	}
	if q.pending == nil {
		q.pending = make(map[string][]dashboardAction)
	}
	jobs, active := q.pending[id]
	if len(jobs) >= 8 {
		return false, true
	}
	if event != "" {
		q.recent[q.next] = event
		q.next = (q.next + 1) % len(q.recent)
	}
	q.pending[id] = append(jobs, action)
	return !active, false
}

func (q *dashboardActions) discard(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.pending, id)
}

func (q *dashboardActions) pop(id string) (dashboardAction, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	jobs := q.pending[id]
	if len(jobs) == 0 {
		delete(q.pending, id)
		return dashboardAction{}, false
	}
	action := jobs[0]
	jobs[0] = dashboardAction{}
	q.pending[id] = jobs[1:]
	return action, true
}

func (i *managedLarkIntake) runDashboardActions(ctx context.Context, id string) {
	for {
		job, ok := i.dashboardQueue.pop(id)
		if !ok {
			return
		}
		if ctx.Err() != nil {
			continue
		}
		// Access may have changed while an earlier operation was running.
		runtime, err := i.loadRuntimeConfig()
		if err != nil {
			scope := intake.CardActionScope(toInternalLarkCardActionInput(job.input))
			msg := managedCardActionMessage(job.input, scope)
			msg.MentionedBot = true
			i.reportDashboardRejection(ctx, job.input, job.at, "config-unavailable")
			i.notifyRuntimeConfigFailure(ctx, msg, scope, err)
			continue
		}
		if !i.cardActionAccessDecisionWithProfile(job.input, runtime.profile).OK {
			i.reportDashboardRejection(ctx, job.input, job.at, "access")
			i.recordInfo(ctx, "callback.denied", map[string]any{"phase": "dashboard_access", "messageId": id})
			continue
		}
		i.dispatchDetachedCardCommand(ctx, job.input, job.at, runtime)
	}
}
