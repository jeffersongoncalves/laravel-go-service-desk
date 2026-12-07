![Laravel Go Service Desk](banners/laravel-go-service-desk.png)

# Laravel Go Service Desk

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-service-desk?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-service-desk/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-service-desk/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-service-desk/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-service-desk?style=flat-square)](LICENSE.md)

IT service desk for [Laravel for Go](https://go.laravel.com): tickets with departments, categories, comments, attachments, watchers, tags and an audit history; SLA policies with per-priority targets on business hours schedules (timezones, holidays, pauses, breach and near-breach checks); a service catalog with request forms and approvals; and a versioned knowledge base with feedback and ticket suggestions. Every change dispatches an event.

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

`Register` adds the migration (26 `service_desk_*` tables) and two commands. Schedule them in the app:

```go
s.Command("service-desk:check-sla-breaches").EveryFiveMinutes()
s.Command("service-desk:close-stale").Daily()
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

The rest (reference prefix `SD`, attachment path, allowed extensions, 10 MB limit, statuses that pause the SLA, `OnHold` by default) is set in code: `sd.New(func(cfg *sd.Config) { cfg.ReferencePrefix = "IT" })`.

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

### Events

`TicketCreated`, `TicketStatusChanged`, `TicketPriorityChanged`, `TicketAssigned`, `TicketUnassigned`, `TicketClosed`, `TicketReopened`, `TicketTagsChanged`, `CommentAdded`, `AttachmentAdded`, `AttachmentRemoved`, `SLAApplied`, `SLABreached`, `SLANearBreach`, `ServiceRequestCreated`, `ServiceRequestStatusChanged`, `ApprovalRequested`, `ApprovalDecisionMade`, `ArticleCreated`, `ArticlePublished`, `ArticleFeedbackReceived`.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
