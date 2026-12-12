package servicedesk

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/model"
)

// EscalationAction is what an escalation rule does.
type EscalationAction string

// Escalation actions.
const (
	// EscalateNotify does nothing itself: listen to EscalationTriggered to notify
	// (action_config notify_users lists who).
	EscalateNotify EscalationAction = "notify"
	// EscalateReassign assigns the ticket to action_config assign_to_type/assign_to_id.
	EscalateReassign EscalationAction = "reassign"
	// EscalateChangePriority sets action_config priority.
	EscalateChangePriority EscalationAction = "change_priority"
	// EscalateCustom runs Config.EscalationHandlers[action_config handler].
	EscalateCustom EscalationAction = "custom"
)

// EscalationRule acts on a ticket when one of its SLA clocks nears or passes its due date:
// TriggerType "before" fires from MinutesBefore minutes before due until due; "after" fires
// MinutesBefore minutes after due. BreachType is an SLABreachType value.
type EscalationRule struct {
	ID            int64
	SLAPolicyID   int64 `db:"sla_policy_id"`
	BreachType    string
	TriggerType   string
	MinutesBefore int
	Action        string
	ActionConfig  *db.JSON[map[string]any]
	IsActive      bool
	SortOrder     int
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (EscalationRule) TableName() string { return "service_desk_escalation_rules" }

// EscalationHandler runs a custom escalation.
type EscalationHandler func(ctx context.Context, rule EscalationRule, t *Ticket) error

func (r EscalationRule) config(key string) string {
	if r.ActionConfig == nil {
		return ""
	}
	switch v := r.ActionConfig.V[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func (r EscalationRule) due(sla TicketSLA, now time.Time) bool {
	var due *time.Time
	switch SLABreachType(r.BreachType) {
	case BreachFirstResponse:
		if sla.FirstRespondedAt != nil {
			return false
		}
		due = sla.FirstResponseDueAt
	case BreachNextResponse:
		due = sla.NextResponseDueAt
	case BreachResolution:
		if sla.ResolvedAt != nil {
			return false
		}
		due = sla.ResolutionDueAt
	}
	if due == nil {
		return false
	}
	offset := time.Duration(r.MinutesBefore) * time.Minute
	switch r.TriggerType {
	case "before":
		return !now.Before(due.Add(-offset)) && now.Before(*due)
	case "after":
		return !now.Before(due.Add(offset))
	}
	return false
}

// Escalate runs rule on t, logs an escalated history entry and dispatches EscalationTriggered.
func Escalate(ctx context.Context, rule EscalationRule, t *Ticket) error {
	switch EscalationAction(rule.Action) {
	case EscalateReassign:
		if id := rule.config("assign_to_id"); id != "" {
			if err := t.Assign(ctx, Actor{Kind: rule.config("assign_to_type"), ID: id}, nil); err != nil {
				return err
			}
		}
	case EscalateChangePriority:
		if p := rule.config("priority"); p != "" {
			if err := t.ChangePriority(ctx, TicketPriority(p), nil); err != nil {
				return err
			}
		}
	case EscalateCustom:
		if handle := settings(ctx).EscalationHandlers[rule.config("handler")]; handle != nil {
			if err := handle(ctx, rule, t); err != nil {
				return err
			}
		}
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionEscalated, field: "escalation_rule", new: strconv.FormatInt(rule.ID, 10),
		description: fmt.Sprintf("Escalation rule %d triggered (%s).", rule.ID, rule.Action)}); err != nil {
		return err
	}
	return emit(ctx, EscalationTriggered{Ticket: *t, Rule: rule})
}

// ProcessEscalations runs every active rule whose window is open on an open ticket with running
// SLA clocks. Each rule fires once per ticket (the escalated history entry remembers it).
func ProcessEscalations(ctx context.Context) (int, error) {
	now := time.Now()
	slas, err := model.Query[TicketSLA]().WhereNull("paused_at").
		WhereRaw("ticket_id IN (SELECT id FROM service_desk_tickets WHERE status NOT IN (?, ?))", string(Closed), string(Resolved)).
		Get(ctx)
	if err != nil {
		return 0, err
	}
	fired := 0
	for _, sla := range slas {
		rules, err := model.Query[EscalationRule]().WhereEq("sla_policy_id", sla.SLAPolicyID).WhereEq("is_active", true).
			OrderBy("sort_order").Get(ctx)
		if err != nil {
			return fired, err
		}
		for _, rule := range rules {
			if !rule.due(sla, now) {
				continue
			}
			done, err := model.Query[TicketHistory]().WhereEq("ticket_id", sla.TicketID).WhereEq("action", string(ActionEscalated)).
				WhereEq("new_value", strconv.FormatInt(rule.ID, 10)).Exists(ctx)
			if err != nil || done {
				if err != nil {
					return fired, err
				}
				continue
			}
			t, err := model.Find[Ticket](ctx, sla.TicketID)
			if err != nil {
				return fired, err
			}
			if err := Escalate(ctx, rule, &t); err != nil {
				return fired, err
			}
			fired++
		}
	}
	return fired, nil
}

// ProcessEscalationsCommand is service-desk:process-escalations.
type ProcessEscalationsCommand struct{}

func (*ProcessEscalationsCommand) Name() string { return "service-desk:process-escalations" }
func (*ProcessEscalationsCommand) Description() string {
	return "Process pending escalation rules for tickets with SLA"
}
func (*ProcessEscalationsCommand) Run(ctx context.Context, out *console.Console) error {
	fired, err := ProcessEscalations(ctx)
	if err != nil {
		return err
	}
	out.Infof("Escalation processing completed: %d rule(s) triggered.", fired)
	return nil
}
