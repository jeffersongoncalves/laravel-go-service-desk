package servicedesk

import (
	"context"

	"go.laravel.com/event"
)

// Events the service desk dispatches. Listen with the framework's event listeners. By is nil when
// nobody acted (a command, the system).

// TicketCreated is dispatched by OpenTicket.
type TicketCreated struct{ Ticket Ticket }

// TicketStatusChanged is dispatched by ChangeStatus.
type TicketStatusChanged struct {
	Ticket   Ticket
	From, To TicketStatus
	By       *Actor
}

// TicketPriorityChanged is dispatched by ChangePriority.
type TicketPriorityChanged struct {
	Ticket   Ticket
	From, To TicketPriority
	By       *Actor
}

// TicketAssigned is dispatched by Assign.
type TicketAssigned struct {
	Ticket   Ticket
	Operator Actor
	By       *Actor
}

// TicketUnassigned is dispatched by Unassign.
type TicketUnassigned struct {
	Ticket Ticket
	By     *Actor
}

// TicketClosed is dispatched when a ticket moves to Closed.
type TicketClosed struct {
	Ticket Ticket
	By     *Actor
}

// TicketReopened is dispatched when a closed ticket moves back to Open.
type TicketReopened struct {
	Ticket Ticket
	By     *Actor
}

// TicketTagsChanged is dispatched by Ticket.SyncTags when something changed.
type TicketTagsChanged struct {
	Ticket         Ticket
	Added, Removed []int64
}

// CommentAdded is dispatched for replies and notes (not system comments).
type CommentAdded struct {
	Ticket  Ticket
	Comment TicketComment
}

// AttachmentAdded is dispatched by Attach.
type AttachmentAdded struct {
	Ticket     Ticket
	Attachment TicketAttachment
}

// AttachmentRemoved is dispatched by TicketAttachment.Remove.
type AttachmentRemoved struct {
	Ticket     Ticket
	Attachment TicketAttachment
	By         *Actor
}

// SLAApplied is dispatched when a ticket's SLA clocks start.
type SLAApplied struct {
	Ticket Ticket
	SLA    TicketSLA
}

// SLABreached is dispatched once per clock by CheckBreaches.
type SLABreached struct {
	Ticket Ticket
	SLA    TicketSLA
	Breach SLABreachType
}

// SLANearBreach is dispatched by CheckNearBreaches on every run.
type SLANearBreach struct {
	Ticket           Ticket
	SLA              TicketSLA
	Breach           SLABreachType
	MinutesRemaining int64
}

// ServiceRequestCreated is dispatched by SubmitRequest.
type ServiceRequestCreated struct{ Request ServiceRequest }

// ServiceRequestStatusChanged is dispatched by ServiceRequest.ChangeStatus.
type ServiceRequestStatusChanged struct {
	Request  ServiceRequest
	From, To ServiceRequestStatus
}

// ApprovalRequested is dispatched for the first pending approval step.
type ApprovalRequested struct{ Approval ServiceRequestApproval }

// ApprovalDecisionMade is dispatched by Decide.
type ApprovalDecisionMade struct{ Approval ServiceRequestApproval }

// ArticleCreated is dispatched by WriteArticle.
type ArticleCreated struct{ Article KBArticle }

// ArticlePublished is dispatched by KBArticle.Publish.
type ArticlePublished struct{ Article KBArticle }

// ArticleFeedbackReceived is dispatched by KBArticle.Feedback.
type ArticleFeedbackReceived struct {
	Article  KBArticle
	Feedback KBArticleFeedback
}

// InboundEmailReceived is dispatched when StoreInbound saves a new email.
type InboundEmailReceived struct{ Email InboundEmail }

// InboundEmailProcessed is dispatched when an email became a ticket or a reply.
type InboundEmailProcessed struct{ Email InboundEmail }

// EscalationTriggered is dispatched when an escalation rule ran on a ticket.
type EscalationTriggered struct {
	Ticket Ticket
	Rule   EscalationRule
}

func emit(ctx context.Context, e any) error { return event.Dispatch(ctx, e) }
