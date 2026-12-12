![Laravel Go Service Desk](banners/laravel-go-service-desk.png)

# Laravel Go Service Desk

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-service-desk?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-service-desk/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-service-desk/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-service-desk/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-service-desk?style=flat-square)](LICENSE.md)

IT service desk for [Laravel for Go](https://go.laravel.com): tickets with departments, categories, comments, attachments, watchers, tags and an audit history; SLA policies with per-priority targets on business hours schedules (timezones, holidays, pauses, breach and near-breach checks); a service catalog with request forms and approvals; a versioned knowledge base with feedback and ticket suggestions; canned responses, escalation rules, inbound email (Mailgun, SendGrid, Resend, Postmark) and a signed HTTP API for satellite apps. Every change dispatches an event.

Go port of [jeffersongoncalves/laravel-service-desk](https://github.com/jeffersongoncalves/laravel-service-desk). Every operation returns an `error`; where the PHP package returns `null` on failure, this one returns an error. A disallowed status change, file, form or approval is a `*web.Error` with status 422; a requester changing a ticket they may not is a 403.

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-service-desk
```

```go
import sd "github.com/jeffersongoncalves/laravel-go-service-desk"

laravel.Options{
	Packages: []laravel.Package{sd.New()},
}
```

`Register` adds the migrations (30 `service_desk_*` tables), four commands, the inbound email job, the webhook routes and, with `APIClients`, the ticket API. Schedule the commands in the app:

```go
s.Command("service-desk:check-sla-breaches").EveryFiveMinutes()
s.Command("service-desk:close-stale").Daily()
s.Command("service-desk:process-escalations").EveryFiveMinutes()
s.Command("service-desk:clean-emails").Daily()
```

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `SERVICE_DESK_ALLOW_REOPEN` | `true` | Closed tickets may go back to open |
| `SERVICE_DESK_AUTO_CLOSE_DAYS` | | `service-desk:close-stale` closes resolved tickets idle this long |
| `SERVICE_DESK_APP_KEY` / `SERVICE_DESK_APP_NAME` | | Stamped on tickets when several apps share the tables |
| `SERVICE_DESK_ATTACHMENT_DISK` | `local` | |
| `SERVICE_DESK_SLA_ENABLED` | `true` | |
| `SERVICE_DESK_SLA_AUTO_APPLY` | `true` | New tickets get the matching SLA policy |
| `SERVICE_DESK_NEAR_BREACH_MINUTES` | `30` | Window of the near-breach warning |
| `SERVICE_DESK_DEFAULT_SCHEDULE_ID` | | Schedule for policies without one (else the active default schedule) |
| `SERVICE_DESK_CATALOG_AUTO_TICKET` | `true` | Service requests open a ticket |
| `SERVICE_DESK_KB_ENABLED` | `true` | Knowledge base suggestions on tickets |
| `SERVICE_DESK_KB_VERSIONING` | `true` | Article edits are saved as versions |
| `SERVICE_DESK_MAILGUN_SIGNING_KEY` | | Mailgun webhook signing key |
| `SERVICE_DESK_SENDGRID_WEBHOOK_USERNAME` / `_PASSWORD` | | Basic auth of the SendGrid Inbound Parse URL |
| `SERVICE_DESK_POSTMARK_WEBHOOK_USERNAME` / `_PASSWORD` | | Basic auth of the Postmark inbound URL |
| `SERVICE_DESK_RESEND_WEBHOOK_SECRET` | | Resend (Svix) signing secret, `whsec_...` |
| `SERVICE_DESK_RESEND_API_KEY` | `RESEND_API_KEY` | Fetches the body Resend's webhook leaves out |
| `SERVICE_DESK_STORE_RAW_PAYLOAD` | `false` | Keep the webhook body on the inbound email |
| `SERVICE_DESK_API_TOLERANCE` | `300` | Seconds a signed API request's timestamp may drift |
| `SERVICE_DESK_API_URL` / `_APP_KEY` / `_SECRET` / `_TIMEOUT` | timeout `10` | Satellite side: the central API and this app's credentials |

The rest (reference prefix `SD`, attachment path, allowed extensions, 10 MB limit, statuses that pause the SLA, `OnHold` by default, webhook prefix `service-desk/webhooks` and API prefix `service-desk/api` with a 60/min throttle, 2 MB inline API attachments, 30-day inbound retention, `APIClients`, `ResolveRequester`, `CannedVariables`, `EscalationHandlers`) is set in code: `sd.New(func(cfg *sd.Config) { cfg.ReferencePrefix = "IT" })`.

## Usage

Requesters, operators and authors are `sd.Actor`s: a kind label and an id of any key type, plus a name and email copied into metadata.

### Tickets

```go
ada := sd.NewActor("User", user.ID).Named(user.Name, user.Email)
bob := sd.NewActor("Operator", operator.ID)

it, err := sd.MakeDepartment(r, "IT Support", "")
it.AddOperator(r, bob, "agent")

ticket, err := sd.OpenTicket(r, ada, sd.NewTicket{
	DepartmentID: it.ID, Title: "VPN down", Description: "Can't connect", Priority: sd.High,
}) // ticket.ReferenceNumber == "SD-00001", SLA clocks started

ticket.Reply(r, bob, "Restarted it")        // first reply by someone else stops the first-response clock
ticket.Note(r, bob, "Checking the gateway") // internal
ticket.ChangeStatus(r, sd.OnHold, &bob)     // only operators; OnHold pauses the SLA clocks
ticket.Close(r, &ada)                       // requesters may close or reopen their own ticket
ticket.Reopen(r, &ada)

vpn, err := sd.MakeTag(r, "VPN", "#FF5733")
ticket.SyncTags(r, []int64{vpn.ID}, &bob)
ticket.Attach(r, ada, "screenshot.png", contents, nil)
ticket.Watch(r, bob)

queue, err := sd.Unassigned().Get(r)
found, err := sd.SearchTickets("VPN").Get(r)
```

### SLA policies

A policy has a target per priority (first response, next response and resolution minutes) and optional conditions; the first active policy by `SortOrder` whose conditions match the ticket applies. With a business hours schedule, due dates count only working minutes in its timezone, skipping holidays.

```go
schedule, err := sd.MakeSchedule(r, "Office", "America/Sao_Paulo", true)
for day := 1; day <= 5; day++ {
	schedule.AddSlot(r, day, "09:00", "18:00") // Sunday = 0
}
schedule.AddHoliday(r, "Christmas", date.Date{Year: 2026, Month: time.December, Day: 25}, true)

policy := sd.SLAPolicy{Name: "High in IT", IsActive: true, BusinessHoursScheduleID: &schedule.ID,
	Conditions: &db.JSON[sd.SLAConditions]{V: sd.SLAConditions{DepartmentIDs: []int64{it.ID}, Priorities: []string{"high"}}}}
model.Create(r, &policy)
first, next, resolution := 60, 120, 480
policy.SetTarget(r, sd.High, &first, &next, &resolution)

clocks, err := ticket.SLA(r)           // nil when no policy applied
breaches, err := sd.CheckBreaches(r, false)
near, err := sd.CheckNearBreaches(r, 30, false)
```

`CheckBreaches` flags each clock once and dispatches `SLABreached`; `CheckNearBreaches` dispatches `SLANearBreach` on every run.

### Service catalog

```go
hardware, err := sd.MakeServiceCategory(r, "Hardware", nil, sd.VisibilityPublic)
laptop, err := sd.MakeService(r, sd.NewService{CategoryID: hardware.ID, Name: "New Laptop",
	DepartmentID: &it.ID, RequiresApproval: true, DefaultPriority: sd.High})
laptop.AddField(r, sd.NewFormField{Name: "model", Label: "Model", Type: sd.FieldSelect,
	Required: true, Options: []string{"Air", "Pro"}})

request, err := sd.SubmitRequest(r, laptop, ada, map[string]any{"model": "Pro"}, "For the new hire")
step, err := request.NextPendingApproval(r)
request, err = step.Decide(r, bob, true, "ok") // the last approval approves the request
```

### Knowledge base

```go
network, err := sd.MakeKBCategory(r, "Network", nil, sd.VisibilityPublic)
article, err := sd.WriteArticle(r, sd.NewArticle{CategoryID: network.ID, Title: "Reset your VPN", Content: "..."}, bob)
article.Revise(r, sd.ArticleChanges{Content: "Open the VPN client, then..."}, bob, "clearer") // version 2
article.Publish(r)
article.Feedback(r, true, &ada, "", "10.0.0.1")

results, err := sd.SearchArticles(r, "vpn", false, 10)
ids, err := ticket.UpdateSuggestedArticles(r) // stored in metadata.suggested_articles
article.LinkTicket(r, &ticket)
```

### Canned responses

```go
replies, err := sd.CannedResponses(&ticket.DepartmentID).Get(r) // active, for the department + global ones
text, err := replies[0].Render(r, ticket, &bob)
```

Placeholders: `{{ticket.reference}}`, `{{ticket.title}}`, `{{ticket.status}}`, `{{ticket.priority}}`, `{{requester.name}}`, `{{requester.email}}`, `{{operator.name}}`, `{{operator.email}}`. Add or override them with `cfg.CannedVariables`; an unknown one stays as written, so a typo shows.

### Escalation rules

Create `sd.EscalationRule` rows on an SLA policy: `BreachType` (`first_response`, `next_response`, `resolution`), `TriggerType` `before` (from `MinutesBefore` minutes before due until due) or `after` (`MinutesBefore` minutes after due), and an `Action`:

| Action | `ActionConfig` | Does |
|---|---|---|
| `notify` | `notify_users` | Nothing itself: listen to `EscalationTriggered` and notify |
| `reassign` | `assign_to_type`, `assign_to_id` | Assigns the ticket |
| `change_priority` | `priority` | Changes the priority |
| `custom` | `handler` | Runs `cfg.EscalationHandlers[handler]` |

`service-desk:process-escalations` (or `sd.ProcessEscalations`) fires each rule once per ticket, logging an `escalated` history entry.

### Inbound email

Point the provider at `POST /service-desk/webhooks/{mailgun,sendgrid,resend,postmark}`. Each route fails closed (403) until its secret is set. An email is stored once per Message-ID and a queued `ProcessInboundEmail` job turns it into a reply (matched by In-Reply-To, References, then a reference number in the subject) or a new ticket with source `email`, in the department of the `sd.EmailChannel` it was sent to, else a department whose email is a recipient, else the first active one. Bodies are stored as escaped text. An email from an unknown sender is ignored. Tell the package who the sender is:

```go
sd.New(func(cfg *sd.Config) {
	cfg.ResolveRequester = func(ctx context.Context, email, name string) (*sd.Actor, error) {
		user, err := model.Query[User]().WhereEq("email", email).First(ctx)
		if db.IsNotFound(err) {
			return nil, nil
		}
		a := sd.NewActor("User", user.ID).Named(user.Name, user.Email)
		return &a, err
	}
})
```

There is no IMAP poller: feed messages from any other source with `sd.StoreInbound(ctx, "imap", sd.InboundMessage{...})`.

### Ticket API for satellite apps

An app without the service desk database reaches a central one over signed HTTP. On the central app, list the satellites:

```go
cfg.APIClients = map[string]sd.APIClient{
	"portal": {Secrets: []string{current, previous}, ActorTypes: []string{"PortalUser"}},
}
```

That adds `/service-desk/api`: `GET|POST tickets`, `GET tickets/by-reference?reference=`, `GET|PATCH tickets/{uuid}`, `POST tickets/{uuid}/status` (open or closed only), `POST tickets/{uuid}/comments` (public replies only), `GET|POST tickets/{uuid}/attachments`, `GET tickets/{uuid}/attachments/{uuid}`, `GET departments`, `GET departments/{id}/categories`. Each request is signed with HMAC-SHA256 over the app key, method, request URI, timestamp, nonce and body hash (`sd.Signature`); a stale timestamp, a reused nonce or a wrong signature is one generic 401. A satellite only sees its own tickets (another app's are 404) and may only act as its `ActorTypes`.

On the satellite, set `SERVICE_DESK_API_URL` (`https://desk.example.com/service-desk/api`), `SERVICE_DESK_API_APP_KEY` and `SERVICE_DESK_API_SECRET`, then:

```go
remote := sd.RemoteFrom(r)
ticket, err := remote.OpenTicket(r, pat, sd.NewRemoteTicket{DepartmentID: 1, Title: "Printer", Description: "Jammed"})
mine, page, err := remote.Tickets(r, pat, "", 1, 15)
remote.Reply(r, pat, ticket.UUID, "Any news?")
remote.Attach(r, pat, ticket.UUID, "log.txt", "text/plain", contents)
remote.ChangeStatus(r, pat, ticket.UUID, sd.Closed)
```

A non-2xx answer is an `*sd.APIError` with its status.

### Events

`TicketCreated`, `TicketStatusChanged`, `TicketPriorityChanged`, `TicketAssigned`, `TicketUnassigned`, `TicketClosed`, `TicketReopened`, `TicketTagsChanged`, `CommentAdded`, `AttachmentAdded`, `AttachmentRemoved`, `SLAApplied`, `SLABreached`, `SLANearBreach`, `ServiceRequestCreated`, `ServiceRequestStatusChanged`, `ApprovalRequested`, `ApprovalDecisionMade`, `ArticleCreated`, `ArticlePublished`, `ArticleFeedbackReceived`, `EscalationTriggered`, `InboundEmailReceived`, `InboundEmailProcessed`.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
