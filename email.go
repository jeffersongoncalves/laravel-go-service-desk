package servicedesk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.laravel.com/console"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/httpclient"
	"go.laravel.com/model"
	"go.laravel.com/queue"
	"go.laravel.com/schema"
	"go.laravel.com/str"
	"go.laravel.com/web"

	webhooksignatures "github.com/jeffersongoncalves/laravel-go-webhook-signatures"
)

// MaxInboundBody caps what a webhook route reads (bytes): providers post at most 25 MB.
const MaxInboundBody = 25 << 20

// Inbound email statuses.
const (
	InboundPending   = "pending"
	InboundProcessed = "processed"
	InboundFailed    = "failed"
	InboundIgnored   = "ignored"
)

// EmailChannel is a mailbox that feeds the help desk: its address, driver (imap, mailgun,
// sendgrid, resend, postmark) and the department its tickets go to. Settings are encrypted.
type EmailChannel struct {
	ID           int64
	DepartmentID *int64
	Name         string
	Driver       string
	EmailAddress string
	Settings     crypt.Encrypted[map[string]any] `json:"-"`
	IsActive     bool
	LastPolledAt *time.Time
	LastError    *string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (EmailChannel) TableName() string { return "service_desk_email_channels" }

// MarkPolled records a successful poll and clears the last error.
func (c *EmailChannel) MarkPolled(ctx context.Context) error {
	return model.Update(ctx, c, db.Values{"last_polled_at": time.Now(), "last_error": nil})
}

// MarkError records why the channel failed.
func (c *EmailChannel) MarkError(ctx context.Context, message string) error {
	return model.Update(ctx, c, db.Values{"last_error": message})
}

// InboundEmail is a received email, kept until it becomes a ticket or a reply (Status).
type InboundEmail struct {
	ID             int64
	EmailChannelID *int64
	MessageID      string
	InReplyTo      *string
	References     *string
	FromAddress    string
	FromName       *string
	ToAddresses    db.JSON[[]string]
	CcAddresses    *db.JSON[[]string]
	Subject        *string
	TextBody       *string
	HTMLBody       *string `db:"html_body"`
	RawPayload     *string
	TicketID       *int64
	CommentID      *int64
	Status         string
	ErrorMessage   *string
	ProcessedAt    *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (InboundEmail) TableName() string { return "service_desk_inbound_emails" }

func (e *InboundEmail) mark(ctx context.Context, values db.Values) error {
	return model.Update(ctx, e, values)
}

// EmailMigrations adds canned responses, escalation rules, email channels, inbound emails and the
// email_message_id columns; Register adds them.
var EmailMigrations = []db.Migration{{Name: "2026_12_12_000000_add_service_desk_email_tables", Run: func(ctx context.Context) error {
	tables := []struct {
		name  string
		build func(t *schema.Blueprint)
	}{
		{"service_desk_canned_responses", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("department_id").Nullable().References("service_desk_departments").NullOnDelete()
			t.String("title").Index()
			t.LongText("body")
			t.Boolean("is_active").Default(true).Index()
			t.Integer("sort_order").Default(0)
			t.Timestamps()
			t.Timestamp("deleted_at").Nullable()
		}},
		{"service_desk_escalation_rules", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("sla_policy_id").References("service_desk_sla_policies").CascadeOnDelete()
			t.String("breach_type").Length(32)
			t.String("trigger_type").Length(16)
			t.Integer("minutes_before").Default(0)
			t.String("action").Length(32)
			t.JSON("action_config").Nullable()
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"service_desk_email_channels", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("department_id").Nullable().References("service_desk_departments").NullOnDelete()
			t.String("name")
			t.String("driver").Length(32)
			t.String("email_address").Unique()
			t.Text("settings")
			t.Boolean("is_active").Default(true).Index()
			t.Timestamp("last_polled_at").Nullable()
			t.Text("last_error").Nullable()
			t.Timestamps()
		}},
		{"service_desk_inbound_emails", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("email_channel_id").Nullable().References("service_desk_email_channels").NullOnDelete()
			t.String("message_id").Unique()
			t.String("in_reply_to").Nullable().Index()
			t.Text("references").Nullable()
			t.String("from_address").Index()
			t.String("from_name").Nullable()
			t.JSON("to_addresses")
			t.JSON("cc_addresses").Nullable()
			t.String("subject").Nullable()
			t.LongText("text_body").Nullable()
			t.LongText("html_body").Nullable()
			t.LongText("raw_payload").Nullable()
			t.ForeignID("ticket_id").Nullable().References("service_desk_tickets").NullOnDelete()
			t.ForeignID("comment_id").Nullable().References("service_desk_ticket_comments").NullOnDelete()
			t.String("status").Length(32).Default(InboundPending)
			t.Text("error_message").Nullable()
			t.Timestamp("processed_at").Nullable()
			t.Timestamps()
			t.Index("created_at")
		}},
	}
	for _, table := range tables {
		if err := schema.Create(ctx, table.name, table.build); err != nil {
			return err
		}
	}
	for _, table := range []string{"service_desk_tickets", "service_desk_ticket_comments"} {
		if err := schema.Alter(ctx, table, func(t *schema.Blueprint) {
			t.String("email_message_id").Nullable().Index()
		}); err != nil {
			return err
		}
	}
	return nil
}}}

// InboundMessage is an email as a provider delivered it. Feed messages from another source (an
// IMAP poller, a test) to StoreInbound.
type InboundMessage struct {
	// MessageID "" = a generated one.
	MessageID  string
	InReplyTo  string
	References string
	// From is the raw From header ("Ada <ada@acme.com>"), used when FromAddress is empty.
	From        string
	FromAddress string
	FromName    string
	To, Cc      []string
	Subject     string
	TextBody    string
	HTMLBody    string
	RawPayload  string
}

var quoteStart = regexp.MustCompile(`(?i)^(>|On .+ wrote:|---+\s*Original Message)`)

// CleanTextBody drops the quoted reply: everything from the first "> ", "On ... wrote:" or
// "--- Original Message" line on.
func CleanTextBody(body string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if quoteStart.MatchString(strings.TrimSpace(line)) {
			lines = lines[:i]
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

var angleAddress = regexp.MustCompile(`<([^>]+)>`)

func parseFrom(raw string) (address, name string) {
	if a, err := mail.ParseAddress(raw); err == nil {
		return a.Address, a.Name
	}
	if m := angleAddress.FindStringSubmatch(raw); m != nil {
		return m[1], strings.Trim(strings.TrimSpace(raw[:strings.Index(raw, "<")]), `"'`)
	}
	return "", ""
}

// StoreInbound saves m once per Message-ID (a redelivery returns the stored email, created
// false), with the channel of driver whose address is the first recipient. A new email
// dispatches InboundEmailReceived and queues ProcessInboundEmail.
func StoreInbound(ctx context.Context, driver string, m InboundMessage) (e InboundEmail, created bool, err error) {
	if m.FromAddress == "" && m.From != "" {
		addr, name := parseFrom(m.From)
		m.FromAddress, m.FromName = addr, cmp.Or(m.FromName, name)
	}
	m.MessageID = cmp.Or(strings.TrimSpace(m.MessageID), "<helpdesk-"+str.UUID()+"@generated>")
	values := db.Values{"in_reply_to": opt(m.InReplyTo), "references": opt(m.References),
		"from_address": m.FromAddress, "from_name": opt(m.FromName), "to_addresses": db.NewJSON(nonNil(m.To)),
		"cc_addresses": db.NewJSON(nonNil(m.Cc)), "subject": opt(m.Subject),
		"text_body": opt(CleanTextBody(m.TextBody)), "html_body": opt(m.HTMLBody),
		"raw_payload": opt(m.RawPayload), "status": InboundPending}
	if len(m.To) > 0 {
		q := model.Query[EmailChannel]().WhereEq("email_address", m.To[0])
		if driver != "" {
			q = q.WhereEq("driver", driver)
		}
		if channel, err := q.First(ctx); err == nil {
			values["email_channel_id"] = channel.ID
		} else if !db.IsNotFound(err) {
			return e, false, err
		}
	}
	e, created, err = model.FirstOrCreate[InboundEmail](ctx, db.Values{"message_id": m.MessageID}, values)
	if err != nil || !created {
		return e, created, err
	}
	if err := emit(ctx, InboundEmailReceived{Email: e}); err != nil {
		return e, true, err
	}
	if _, err := queue.Dispatch(ctx, ProcessInboundEmail{Email: e}); err != nil {
		// Forget it, or the redelivery would be taken for a duplicate and lost.
		return e, true, errors.Join(err, model.Delete(ctx, &e))
	}
	return e, true, nil
}

// ProcessInboundEmail turns a pending inbound email into a reply on the ticket it answers, or a
// new ticket. Failures are recorded on the email (status failed, error_message).
type ProcessInboundEmail struct {
	Email InboundEmail `queue:"model"`
}

func (ProcessInboundEmail) JobName() string { return "service-desk:process-inbound-email" }

func (j ProcessInboundEmail) Handle(ctx context.Context) error {
	e := j.Email
	if e.Status != InboundPending {
		return nil
	}
	if err := processInbound(ctx, &e); err != nil {
		return e.mark(ctx, db.Values{"status": InboundFailed, "error_message": err.Error()})
	}
	return nil
}

func processInbound(ctx context.Context, e *InboundEmail) error {
	if e.FromAddress == "" {
		return errors.New("No sender address found.")
	}
	var requester *Actor
	var err error
	if resolve := settings(ctx).ResolveRequester; resolve != nil {
		if requester, err = resolve(ctx, e.FromAddress, deref(e.FromName)); err != nil {
			return err
		}
	}
	if requester == nil {
		return e.mark(ctx, db.Values{"status": InboundIgnored, "processed_at": time.Now()})
	}
	ticket, err := ResolveThread(ctx, deref(e.InReplyTo), deref(e.References), deref(e.Subject))
	if err != nil {
		return err
	}
	body := bodyAsHTML(e)
	if ticket != nil {
		if body == "" {
			return e.mark(ctx, db.Values{"status": InboundIgnored, "processed_at": time.Now()})
		}
		c, err := ticket.comment(ctx, requester, body, Reply, e.MessageID)
		if err != nil {
			return err
		}
		if err := e.mark(ctx, db.Values{"status": InboundProcessed, "ticket_id": ticket.ID, "comment_id": c.ID, "processed_at": time.Now()}); err != nil {
			return err
		}
	} else {
		subject := cmp.Or(deref(e.Subject), "No Subject")
		department, err := inboundDepartment(ctx, e)
		if err != nil {
			return err
		}
		t, err := OpenTicket(ctx, *requester, NewTicket{DepartmentID: department, Title: subject,
			Description: cmp.Or(body, html.EscapeString(subject)), Source: "email", EmailMessageID: e.MessageID})
		if err != nil {
			return err
		}
		if err := e.mark(ctx, db.Values{"status": InboundProcessed, "ticket_id": t.ID, "processed_at": time.Now()}); err != nil {
			return err
		}
	}
	return emit(ctx, InboundEmailProcessed{Email: *e})
}

var tags = regexp.MustCompile(`<[^>]*>`)

// bodyAsHTML reduces an untrusted body to escaped text with <br> line breaks, so nothing the
// sender wrote is stored as markup.
func bodyAsHTML(e *InboundEmail) string {
	text := deref(e.TextBody)
	if e.TextBody == nil {
		text = html.UnescapeString(tags.ReplaceAllString(deref(e.HTMLBody), ""))
	}
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>\n")
}

func inboundDepartment(ctx context.Context, e *InboundEmail) (int64, error) {
	if e.EmailChannelID != nil {
		if c, err := model.Find[EmailChannel](ctx, *e.EmailChannelID); err == nil && c.DepartmentID != nil {
			return *c.DepartmentID, nil
		}
	}
	for _, address := range e.ToAddresses.V {
		c, err := model.Query[EmailChannel]().WhereEq("email_address", address).WhereEq("is_active", true).First(ctx)
		if err == nil && c.DepartmentID != nil {
			return *c.DepartmentID, nil
		}
		if d, err := ActiveDepartments().WhereEq("email", address).First(ctx); err == nil {
			return d.ID, nil
		}
	}
	d, err := ActiveDepartments().First(ctx)
	if db.IsNotFound(err) {
		return 0, errors.New("No active department found to assign the ticket.")
	}
	return d.ID, err
}

// ResolveThread finds the ticket an email answers: by In-Reply-To, then the References (newest
// first), against the Message-ID of tickets and comments, then by a reference number
// (<prefix>-123) in the subject. nil when none matches.
func ResolveThread(ctx context.Context, inReplyTo, references, subject string) (*Ticket, error) {
	ids := strings.Fields(references)
	slices.Reverse(ids)
	if inReplyTo = strings.TrimSpace(inReplyTo); inReplyTo != "" {
		ids = append([]string{inReplyTo}, ids...)
	}
	for _, id := range ids {
		t, err := model.Query[Ticket]().WhereEq("email_message_id", id).First(ctx)
		if err == nil {
			return &t, nil
		}
		if !db.IsNotFound(err) {
			return nil, err
		}
		c, err := model.Query[TicketComment]().WhereEq("email_message_id", id).First(ctx)
		if err == nil {
			t, err := model.Find[Ticket](ctx, c.TicketID)
			return &t, err
		}
		if !db.IsNotFound(err) {
			return nil, err
		}
	}
	prefix := settings(ctx).ReferencePrefix
	if m := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(prefix) + `-(\d+)`).FindStringSubmatch(subject); m != nil {
		t, err := model.Query[Ticket]().WhereEq("reference_number", prefix+"-"+m[1]).First(ctx)
		if db.IsNotFound(err) {
			return nil, nil
		}
		return &t, err
	}
	return nil, nil
}

// CleanInboundEmails deletes processed and ignored emails older than days (0 =
// Config.InboundRetentionDays).
func CleanInboundEmails(ctx context.Context, days int) (int64, error) {
	if days <= 0 {
		days = settings(ctx).InboundRetentionDays
	}
	return model.Query[InboundEmail]().WhereIn("status", []string{InboundProcessed, InboundIgnored}).
		Where("created_at", "<", time.Now().AddDate(0, 0, -days)).Delete(ctx)
}

// CleanEmailsCommand is service-desk:clean-emails [--days N].
type CleanEmailsCommand struct{ days int }

func (*CleanEmailsCommand) Name() string        { return "service-desk:clean-emails" }
func (*CleanEmailsCommand) Description() string { return "Clean old processed inbound emails" }
func (c *CleanEmailsCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&c.days, "days", 0, "Days to retain (default: Config.InboundRetentionDays)")
}
func (c *CleanEmailsCommand) Run(ctx context.Context, out *console.Console) error {
	deleted, err := CleanInboundEmails(ctx, c.days)
	if err != nil {
		return err
	}
	out.Infof("Deleted %d inbound email(s) older than %d days.", deleted, cmp.Or(c.days, settings(ctx).InboundRetentionDays))
	return nil
}

var verifier = webhooksignatures.WithConfig(webhooksignatures.DefaultConfig())

// inbound is the webhook route of driver: it checks the provider's signature (403 when it fails
// or its secret is not set), parses the payload and stores the email.
func (s *ServiceDesk) inbound(driver string) func(r *web.Request) *web.Response {
	return func(r *web.Request) *web.Response {
		body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, MaxInboundBody))
		if err != nil {
			return web.Abort(http.StatusRequestEntityTooLarge)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		cfg := s.config
		hook := webhooksignatures.Webhook{Header: r.Header, Body: body}
		var ok bool
		switch driver {
		case "mailgun":
			// Inbound routes post multipart forms; the verifier reads the three fields.
			hook.Body = []byte(url.Values{"timestamp": {r.PostFormValue("timestamp")}, "token": {r.PostFormValue("token")},
				"signature": {r.PostFormValue("signature")}}.Encode())
			ok = verifier.VerifyWith(r, webhooksignatures.Mailgun, hook, cfg.MailgunSigningKey)
		case "sendgrid":
			// SendGrid Inbound Parse is authenticated by basic auth in the URL, as Postmark is.
			ok = verifier.VerifyWith(r, webhooksignatures.Postmark, hook, basicAuth(cfg.SendGridWebhookUsername, cfg.SendGridWebhookPassword))
		case "postmark":
			ok = verifier.VerifyWith(r, webhooksignatures.Postmark, hook, basicAuth(cfg.PostmarkWebhookUsername, cfg.PostmarkWebhookPassword))
		case "resend":
			ok = verifier.VerifyWith(r, webhooksignatures.Resend, hook, cfg.ResendWebhookSecret)
		}
		if !ok {
			return web.Fail(&web.Error{Status: http.StatusForbidden, Message: "Invalid webhook signature."})
		}
		m, ignore, err := parseInbound(r, driver, body)
		if err != nil {
			return web.Fail(err)
		}
		if ignore {
			return web.JSON(map[string]string{"status": "ignored"})
		}
		if cfg.StoreRawPayload {
			m.RawPayload = string(body)
		}
		if _, _, err := StoreInbound(r, driver, m); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]string{"status": "ok"})
	}
}

func basicAuth(user, password string) string {
	if user == "" || password == "" {
		return ""
	}
	return user + ":" + password
}

func parseInbound(r *web.Request, driver string, body []byte) (m InboundMessage, ignore bool, err error) {
	form := r.PostFormValue
	switch driver {
	case "mailgun":
		m = InboundMessage{MessageID: cmp.Or(form("Message-Id"), form("message-id")), InReplyTo: form("In-Reply-To"),
			References: form("References"), From: cmp.Or(form("from"), form("sender")),
			Subject: cmp.Or(form("subject"), form("Subject")), TextBody: form("body-plain"), HTMLBody: form("body-html")}
		if to := form("recipient"); to != "" {
			m.To = []string{to}
		}
	case "sendgrid":
		headers := form("headers")
		m = InboundMessage{MessageID: header(headers, "Message-ID"), InReplyTo: header(headers, "In-Reply-To"),
			References: header(headers, "References"), From: form("from"), Subject: form("subject"),
			TextBody: form("text"), HTMLBody: form("html")}
		var envelope struct {
			To []string `json:"to"`
		}
		if json.Unmarshal([]byte(form("envelope")), &envelope) == nil && len(envelope.To) > 0 {
			m.To = envelope.To
		} else if to := form("to"); to != "" {
			m.To = []string{to}
		}
		if cc := form("cc"); cc != "" {
			m.Cc = []string{cc}
		}
	case "postmark":
		var p struct {
			MessageID, From, FromName, To, Cc, Subject, TextBody, HtmlBody string
			FromFull                                                       struct{ Email, Name string }
			ToFull, CcFull                                                 []struct{ Email string }
			Headers                                                        []struct{ Name, Value string }
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return m, false, &web.Error{Status: http.StatusBadRequest, Message: "Invalid payload."}
		}
		find := func(name string) string {
			for _, h := range p.Headers {
				if strings.EqualFold(h.Name, name) {
					return h.Value
				}
			}
			return ""
		}
		m = InboundMessage{MessageID: p.MessageID, InReplyTo: find("In-Reply-To"), References: find("References"),
			From: p.From, FromAddress: p.FromFull.Email, FromName: cmp.Or(p.FromName, p.FromFull.Name),
			To: recipients(p.ToFull, p.To), Cc: recipients(p.CcFull, p.Cc), Subject: p.Subject,
			TextBody: p.TextBody, HTMLBody: p.HtmlBody}
	case "resend":
		var p struct {
			Type string `json:"type"`
			Data struct {
				EmailID   string   `json:"email_id"`
				MessageID string   `json:"message_id"`
				From      string   `json:"from"`
				To        []string `json:"to"`
				Cc        []string `json:"cc"`
				Subject   string   `json:"subject"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return m, false, &web.Error{Status: http.StatusBadRequest, Message: "Invalid payload."}
		}
		if p.Type != "email.received" {
			return m, true, nil
		}
		m = InboundMessage{MessageID: p.Data.MessageID, From: p.Data.From, To: p.Data.To, Cc: p.Data.Cc, Subject: p.Data.Subject}
		// The webhook carries no body: fetch it.
		if key := settings(r).ResendAPIKey; p.Data.EmailID != "" && key != "" {
			err = fetchResend(r, key, p.Data.EmailID, &m)
		}
	}
	return m, false, err
}

func header(raw, name string) string {
	if m := regexp.MustCompile(`(?im)^` + regexp.QuoteMeta(name) + `:\s*(.+)$`).FindStringSubmatch(raw); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func recipients(full []struct{ Email string }, fallback string) []string {
	var out []string
	for _, r := range full {
		out = append(out, r.Email)
	}
	if len(out) == 0 && fallback != "" {
		for _, a := range strings.Split(fallback, ",") {
			out = append(out, strings.TrimSpace(a))
		}
	}
	return out
}

func fetchResend(ctx context.Context, key, emailID string, m *InboundMessage) error {
	res, err := httpclient.BaseURL("https://api.resend.com").Token(key).AcceptJSON().Get(ctx, "/emails/"+url.PathEscape(emailID))
	if err != nil {
		return err
	}
	if res.Failed() {
		return fmt.Errorf("Failed to fetch email content from Resend API: %d", res.Status)
	}
	var data struct {
		Text    string `json:"text"`
		HTML    string `json:"html"`
		Headers []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
	}
	if err := json.Unmarshal(res.Body, &data); err != nil {
		return err
	}
	m.TextBody, m.HTMLBody = data.Text, data.HTML
	for _, h := range data.Headers {
		switch {
		case strings.EqualFold(h.Name, "In-Reply-To"):
			m.InReplyTo = h.Value
		case strings.EqualFold(h.Name, "References"):
			m.References = h.Value
		}
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
