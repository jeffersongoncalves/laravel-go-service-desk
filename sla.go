package servicedesk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
)

// ErrNoWorkingTime is returned by DueDate when a year passes without a working minute.
var ErrNoWorkingTime = errors.New("servicedesk: the business hours schedule has no working time; cannot compute a due date")

func minutesOf(clock string) (int, bool) {
	h, m, ok := strings.Cut(clock, ":")
	if len(m) > 2 {
		m = m[:2]
	}
	hours, err1 := strconv.Atoi(h)
	minutes, err2 := strconv.Atoi(m)
	return hours*60 + minutes, ok && err1 == nil && err2 == nil
}

func location(name string) (*time.Location, error) {
	if name == "" || strings.EqualFold(name, "UTC") {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("servicedesk: unknown business hours timezone `%s`: %w", name, err)
	}
	return loc, nil
}

type slot struct{ day, start, end int }

// BusinessCalendar is a schedule loaded for date math: weekly slots and holidays in a timezone.
type BusinessCalendar struct {
	loc      *time.Location
	slots    []slot
	holidays []Holiday
}

// NewBusinessCalendar builds a calendar from plain values (only DayOfWeek, StartTime and EndTime
// of the slots, Date and IsRecurring of the holidays are read). An unknown timezone is an error.
func NewBusinessCalendar(timezone string, slots []BusinessHoursTimeSlot, holidays []Holiday) (*BusinessCalendar, error) {
	loc, err := location(timezone)
	if err != nil {
		return nil, err
	}
	c := &BusinessCalendar{loc: loc, holidays: holidays}
	for _, s := range slots {
		start, ok1 := minutesOf(s.StartTime)
		end, ok2 := minutesOf(s.EndTime)
		if ok1 && ok2 && start < end {
			c.slots = append(c.slots, slot{s.DayOfWeek, start, end})
		}
	}
	slices.SortFunc(c.slots, func(a, b slot) int {
		return cmp.Or(cmp.Compare(a.day, b.day), cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end))
	})
	return c, nil
}

// LoadCalendar loads a schedule with its time slots and holidays.
func LoadCalendar(ctx context.Context, schedule BusinessHoursSchedule) (*BusinessCalendar, error) {
	slots, err := model.Query[BusinessHoursTimeSlot]().WhereEq("schedule_id", schedule.ID).Get(ctx)
	if err != nil {
		return nil, err
	}
	holidays, err := model.Query[Holiday]().WhereEq("schedule_id", schedule.ID).Get(ctx)
	if err != nil {
		return nil, err
	}
	return NewBusinessCalendar(schedule.Timezone, slots, holidays)
}

// IsHoliday reports whether d (in the schedule's timezone) is a holiday.
func (c *BusinessCalendar) IsHoliday(d date.Date) bool {
	return slices.ContainsFunc(c.holidays, func(h Holiday) bool {
		return h.Date == d || (h.IsRecurring && h.Date.Month == d.Month && h.Date.Day == d.Day)
	})
}

// IsBusinessHour reports whether at falls inside a time slot on a working day.
func (c *BusinessCalendar) IsBusinessHour(at time.Time) bool {
	local := at.In(c.loc)
	if c.IsHoliday(date.Of(local)) {
		return false
	}
	minute := local.Hour()*60 + local.Minute()
	return slices.ContainsFunc(c.slots, func(s slot) bool {
		return s.day == int(local.Weekday()) && s.start <= minute && minute < s.end
	})
}

// DueDate is start plus minutes of working time. Without slots it's plain wall-clock time.
func (c *BusinessCalendar) DueDate(start time.Time, minutes int) (time.Time, error) {
	remaining := time.Duration(max(minutes, 0)) * time.Minute
	if len(c.slots) == 0 || remaining == 0 {
		return start.Add(remaining), nil
	}
	cursor := start
	day := date.Of(start.In(c.loc))
	for idle := 0; idle <= 366; day = day.AddDays(1) {
		worked := false
		if !c.IsHoliday(day) {
			// ponytail: slot times are offsets from local midnight, so a DST change inside a slot
			// shifts it by the jump; use whole-hour slots away from 02:00 if that matters.
			midnight := day.In(c.loc)
			for _, s := range c.slots {
				if s.day != int(day.Weekday()) {
					continue
				}
				open := midnight.Add(time.Duration(s.start) * time.Minute)
				closing := midnight.Add(time.Duration(s.end) * time.Minute)
				from := cursor
				if from.Before(open) {
					from = open
				}
				if !from.Before(closing) {
					continue
				}
				worked = true
				available := closing.Sub(from)
				if remaining <= available {
					return from.Add(remaining), nil
				}
				remaining -= available
				cursor = closing
			}
		}
		if worked {
			idle = 0
		} else {
			idle++
		}
	}
	return time.Time{}, ErrNoWorkingTime
}

// defaultSchedule is the schedule a policy without one uses: SERVICE_DESK_DEFAULT_SCHEDULE_ID,
// else the active default schedule (nil when none).
func defaultSchedule(ctx context.Context) (*BusinessHoursSchedule, error) {
	var (
		s   BusinessHoursSchedule
		err error
	)
	if id := settings(ctx).DefaultScheduleID; id != 0 {
		s, err = model.Find[BusinessHoursSchedule](ctx, id)
	} else {
		s, err = model.Query[BusinessHoursSchedule]().WhereEq("is_active", true).WhereEq("is_default", true).First(ctx)
	}
	if db.IsNotFound(err) {
		return nil, nil
	}
	return &s, err
}

// DueDate is start plus minutes of working time on schedule (or the default one when nil;
// wall-clock time when there is none).
func DueDate(ctx context.Context, start time.Time, minutes int, schedule *BusinessHoursSchedule) (time.Time, error) {
	if schedule == nil {
		var err error
		if schedule, err = defaultSchedule(ctx); err != nil {
			return time.Time{}, err
		}
	}
	if schedule == nil {
		return start.Add(time.Duration(max(minutes, 0)) * time.Minute), nil
	}
	calendar, err := LoadCalendar(ctx, *schedule)
	if err != nil {
		return time.Time{}, err
	}
	return calendar.DueDate(start, minutes)
}

func listed[T any](list []T, match func(T) bool) bool {
	return len(list) == 0 || slices.ContainsFunc(list, match)
}

// Matches reports whether the policy's Conditions cover t.
func (p *SLAPolicy) Matches(t *Ticket) bool {
	if p.Conditions == nil {
		return true
	}
	c := p.Conditions.V
	return listed(c.DepartmentIDs, func(id int64) bool { return id == t.DepartmentID }) &&
		listed(c.CategoryIDs, func(id int64) bool { return t.CategoryID != nil && *t.CategoryID == id }) &&
		listed(c.Priorities, func(p string) bool { return p == t.Priority }) &&
		listed(c.Sources, func(s string) bool { return s == t.Source })
}

// MatchingPolicy is the first active policy, by sort_order, whose conditions match t (nil when
// none).
func MatchingPolicy(ctx context.Context, t *Ticket) (*SLAPolicy, error) {
	policies, err := model.Query[SLAPolicy]().WhereEq("is_active", true).OrderBy("sort_order").OrderBy("id").Get(ctx)
	if err != nil {
		return nil, err
	}
	for i := range policies {
		if policies[i].Matches(t) {
			return &policies[i], nil
		}
	}
	return nil, nil
}

// SetTarget sets the minutes for one priority (nil = no target for that clock).
func (p *SLAPolicy) SetTarget(ctx context.Context, priority TicketPriority, firstResponse, nextResponse, resolution *int) (SLATarget, error) {
	target, err := model.Query[SLATarget]().WhereEq("sla_policy_id", p.ID).WhereEq("priority", string(priority)).First(ctx)
	if err == nil {
		return target, model.Update(ctx, &target, db.Values{"first_response_time": firstResponse,
			"next_response_time": nextResponse, "resolution_time": resolution})
	}
	if !db.IsNotFound(err) {
		return target, err
	}
	target = SLATarget{SLAPolicyID: p.ID, Priority: string(priority), FirstResponseTime: firstResponse,
		NextResponseTime: nextResponse, ResolutionTime: resolution}
	return target, model.Create(ctx, &target)
}

// applySLA starts the ticket's SLA clocks from now: policy, or the matching one. Returns nil when
// SLA is off, nothing matches or the policy has no target for the ticket's priority.
func applySLA(ctx context.Context, t *Ticket, policy *SLAPolicy) (*TicketSLA, error) {
	if !settings(ctx).SLAEnabled {
		return nil, nil
	}
	if policy == nil {
		var err error
		if policy, err = MatchingPolicy(ctx, t); err != nil || policy == nil {
			return nil, err
		}
	}
	target, err := model.Query[SLATarget]().WhereEq("sla_policy_id", policy.ID).WhereEq("priority", t.Priority).First(ctx)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var schedule *BusinessHoursSchedule
	if policy.BusinessHoursScheduleID != nil {
		s, err := model.Find[BusinessHoursSchedule](ctx, *policy.BusinessHoursScheduleID)
		if err != nil && !db.IsNotFound(err) {
			return nil, err
		}
		if err == nil {
			schedule = &s
		}
	}
	now := time.Now()
	var dues [3]*time.Time
	for i, minutes := range []*int{target.FirstResponseTime, target.NextResponseTime, target.ResolutionTime} {
		if minutes != nil {
			due, err := DueDate(ctx, now, *minutes, schedule)
			if err != nil {
				return nil, err
			}
			dues[i] = &due
		}
	}
	values := db.Values{"sla_policy_id": policy.ID, "priority_at_assignment": t.Priority,
		"first_response_due_at": dues[0], "next_response_due_at": dues[1], "resolution_due_at": dues[2]}
	sla, err := clocks(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if sla != nil {
		err = model.Update(ctx, sla, values)
	} else {
		sla = &TicketSLA{TicketID: t.ID, SLAPolicyID: policy.ID, PriorityAtAssignment: t.Priority,
			FirstResponseDueAt: dues[0], NextResponseDueAt: dues[1], ResolutionDueAt: dues[2]}
		err = model.Create(ctx, sla)
	}
	if err != nil {
		return nil, err
	}
	if err := model.Update(ctx, t, db.Values{"sla_policy_id": policy.ID}); err != nil {
		return nil, err
	}
	if err := logSystem(ctx, t.ID, ActionSLAApplied, fmt.Sprintf("SLA policy %s applied.", policy.Name)); err != nil {
		return nil, err
	}
	return sla, emit(ctx, SLAApplied{Ticket: *t, SLA: *sla})
}

func clocks(ctx context.Context, ticketID int64) (*TicketSLA, error) {
	sla, err := model.Query[TicketSLA]().WhereEq("ticket_id", ticketID).First(ctx)
	if db.IsNotFound(err) {
		return nil, nil
	}
	return &sla, err
}

func later(at *time.Time, d time.Duration) *time.Time {
	if at == nil {
		return nil
	}
	return ptr(at.Add(d))
}

// trackStatus pauses the clocks entering a pause status (on_hold by default); leaving it pushes
// the open due dates by the paused time. Reaching resolved stamps resolved_at; reopening clears
// it.
func trackStatus(ctx context.Context, ticketID int64, from, to TicketStatus) error {
	sla, err := clocks(ctx, ticketID)
	if err != nil || sla == nil {
		return err
	}
	pauses := settings(ctx).PauseOnStatuses
	now := time.Now()
	switch {
	case slices.Contains(pauses, to) && !slices.Contains(pauses, from) && sla.PausedAt == nil:
		err = model.Update(ctx, sla, db.Values{"paused_at": now})
	case slices.Contains(pauses, from) && !slices.Contains(pauses, to) && sla.PausedAt != nil:
		paused := max(now.Sub(*sla.PausedAt).Truncate(time.Minute), 0)
		values := db.Values{"paused_minutes": sla.PausedMinutes + int(paused.Minutes()), "paused_at": nil,
			"next_response_due_at": later(sla.NextResponseDueAt, paused), "resolution_due_at": later(sla.ResolutionDueAt, paused)}
		if sla.FirstRespondedAt == nil {
			values["first_response_due_at"] = later(sla.FirstResponseDueAt, paused)
		}
		err = model.Update(ctx, sla, values)
	}
	if err != nil {
		return err
	}
	switch {
	case to == Resolved && sla.ResolvedAt == nil:
		return model.Update(ctx, sla, db.Values{"resolved_at": now})
	case to == Open && sla.ResolvedAt != nil:
		return model.Update(ctx, sla, db.Values{"resolved_at": nil})
	}
	return nil
}

// recordFirstResponse stops the first-response clock.
func recordFirstResponse(ctx context.Context, ticketID int64) error {
	sla, err := clocks(ctx, ticketID)
	if err != nil || sla == nil || sla.FirstRespondedAt != nil {
		return err
	}
	return model.Update(ctx, sla, db.Values{"first_responded_at": time.Now()})
}

// Breach is one SLA clock that ran out (or is about to).
type Breach struct {
	Ticket Ticket
	SLA    TicketSLA
	Kind   SLABreachType
	// MinutesRemaining is the minutes until the due date, for near breaches; 0 for breaches.
	MinutesRemaining int64
}

type clock struct {
	kind SLABreachType
	due  *time.Time
	live bool
}

// running is each clock's kind, due date and whether it still runs.
func running(sla *TicketSLA) []clock {
	return []clock{
		{BreachFirstResponse, sla.FirstResponseDueAt, !sla.FirstResponseBreached && sla.FirstRespondedAt == nil},
		{BreachNextResponse, sla.NextResponseDueAt, !sla.NextResponseBreached},
		{BreachResolution, sla.ResolutionDueAt, !sla.ResolutionBreached && sla.ResolvedAt == nil},
	}
}

type ticketClocks struct {
	ticket Ticket
	sla    TicketSLA
}

// dueBefore is the running clocks of open, unpaused tickets whose due date is before until.
func dueBefore(ctx context.Context, until time.Time) ([]ticketClocks, error) {
	type B = *model.Builder[TicketSLA]
	slas, err := model.Query[TicketSLA]().WhereNull("paused_at").WhereGroup(func(q B) B {
		return q.WhereGroup(func(q B) B {
			return q.WhereEq("first_response_breached", false).WhereNull("first_responded_at").WhereLt("first_response_due_at", until)
		}).OrWhereGroup(func(q B) B {
			return q.WhereEq("next_response_breached", false).WhereLt("next_response_due_at", until)
		}).OrWhereGroup(func(q B) B {
			return q.WhereEq("resolution_breached", false).WhereNull("resolved_at").WhereLt("resolution_due_at", until)
		})
	}).Get(ctx)
	if err != nil {
		return nil, err
	}
	var found []ticketClocks
	for _, sla := range slas {
		ticket, err := model.Find[Ticket](ctx, sla.TicketID)
		if db.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if ticket.CurrentStatus().IsOpen() {
			found = append(found, ticketClocks{ticket, sla})
		}
	}
	return found, nil
}

// CheckBreaches flags running clocks of open tickets whose due date passed, once each: history
// entry plus SLABreached. Paused tickets don't breach. dryRun only lists them.
func CheckBreaches(ctx context.Context, dryRun bool) ([]Breach, error) {
	now := time.Now()
	found, err := dueBefore(ctx, now)
	if err != nil {
		return nil, err
	}
	var breaches []Breach
	for _, f := range found {
		for _, c := range running(&f.sla) {
			if !c.live || c.due == nil || !c.due.Before(now) {
				continue
			}
			if !dryRun {
				if err := model.Update(ctx, &f.sla, db.Values{string(c.kind) + "_breached": true}); err != nil {
					return breaches, err
				}
				if err := logSystem(ctx, f.ticket.ID, ActionSLABreached, fmt.Sprintf("SLA %s target breached.", c.kind)); err != nil {
					return breaches, err
				}
				if err := emit(ctx, SLABreached{Ticket: f.ticket, SLA: f.sla, Breach: c.kind}); err != nil {
					return breaches, err
				}
			}
			breaches = append(breaches, Breach{Ticket: f.ticket, SLA: f.sla, Kind: c.kind})
		}
	}
	return breaches, nil
}

// CheckNearBreaches lists running clocks due within minutes (0 = SERVICE_DESK_NEAR_BREACH_MINUTES,
// default 30), dispatching SLANearBreach unless dryRun. Nothing is stored, so each run warns
// again.
func CheckNearBreaches(ctx context.Context, minutes int, dryRun bool) ([]Breach, error) {
	if minutes <= 0 {
		minutes = settings(ctx).NearBreachMinutes
	}
	now := time.Now()
	until := now.Add(time.Duration(minutes) * time.Minute)
	found, err := dueBefore(ctx, until)
	if err != nil {
		return nil, err
	}
	var near []Breach
	for _, f := range found {
		for _, c := range running(&f.sla) {
			if !c.live || c.due == nil || !c.due.After(now) || c.due.After(until) {
				continue
			}
			b := Breach{Ticket: f.ticket, SLA: f.sla, Kind: c.kind, MinutesRemaining: int64(c.due.Sub(now) / time.Minute)}
			if !dryRun {
				if err := emit(ctx, SLANearBreach{Ticket: b.Ticket, SLA: b.SLA, Breach: b.Kind, MinutesRemaining: b.MinutesRemaining}); err != nil {
					return near, err
				}
			}
			near = append(near, b)
		}
	}
	return near, nil
}

// SLA is the ticket's SLA clocks, or nil when no policy applied.
func (t *Ticket) SLA(ctx context.Context) (*TicketSLA, error) { return clocks(ctx, t.ID) }

// ApplySLA starts (or restarts) the SLA clocks from now with policy, or the matching one when
// nil. Returns nil when SLA is off, nothing matches or there's no target for the priority.
func (t *Ticket) ApplySLA(ctx context.Context, policy *SLAPolicy) (*TicketSLA, error) {
	return applySLA(ctx, t, policy)
}

// MakeSchedule creates an active business hours schedule. An unknown timezone is an error.
func MakeSchedule(ctx context.Context, name, timezone string, isDefault bool) (BusinessHoursSchedule, error) {
	if _, err := location(timezone); err != nil {
		return BusinessHoursSchedule{}, err
	}
	s := BusinessHoursSchedule{Name: name, Timezone: timezone, IsDefault: isDefault, IsActive: true}
	return s, model.Create(ctx, &s)
}

// AddSlot adds a working window, e.g. AddSlot(ctx, 1, "09:00", "18:00") for Monday (Sunday = 0).
// A bad day or bad times is a 422 error.
func (s *BusinessHoursSchedule) AddSlot(ctx context.Context, dayOfWeek int, start, end string) (BusinessHoursTimeSlot, error) {
	from, ok1 := minutesOf(start)
	to, ok2 := minutesOf(end)
	if dayOfWeek < 0 || dayOfWeek > 6 || !ok1 || !ok2 || from >= to || to > 1440 {
		return BusinessHoursTimeSlot{}, invalid("Invalid time slot: day %d, %s-%s.", dayOfWeek, start, end)
	}
	slot := BusinessHoursTimeSlot{ScheduleID: s.ID, DayOfWeek: dayOfWeek, StartTime: start, EndTime: end}
	return slot, model.Create(ctx, &slot)
}

// AddHoliday adds a holiday; recurring repeats it every year on the same day.
func (s *BusinessHoursSchedule) AddHoliday(ctx context.Context, name string, day date.Date, recurring bool) (Holiday, error) {
	h := Holiday{ScheduleID: s.ID, Name: name, Date: day, IsRecurring: recurring}
	return h, model.Create(ctx, &h)
}
