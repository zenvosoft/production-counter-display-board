package domain

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/platform/audit"
	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/store"
)

const maxShift = 16 * time.Hour

func (s *Service) calc(tx *store.Tx, sh Shift) calc {
	return newCalc(sh,
		s.jobs.List(tx, func(j Job) bool { return j.ShiftID == sh.ID }),
		s.counts.List(tx, func(c Count) bool { return c.ShiftID == sh.ID }))
}

// JobInput is the product part of a form.
type JobInput struct {
	ProductID int64
	Order     string
	Quantity  int64
	Setup     int64
	Start     time.Time // empty: now, or the start of the shift
}

// ShiftInput opens a shift, either from a plan or with its own times.
type ShiftInput struct {
	LineID int64
	PlanID int64
	Day    time.Time
	Name   string
	Start  time.Time
	End    time.Time
	Crew   int64
	Leader string
	Job    JobInput
}

// OpenShift starts a shift with its first job. Shifts that are already over
// can be entered too, for example from a paper record.
func (s *Service) OpenShift(actor string, in ShiftInput) (int64, error) {
	var id int64
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, in.LineID)
		if err != nil || !l.Active {
			return fault.Invalid("line_id", "Choose an active line.")
		}
		sh := Shift{LineID: l.ID, Name: in.Name, Start: in.Start.UTC(), End: in.End.UTC(), Crew: in.Crew, Leader: in.Leader}
		if in.PlanID != 0 {
			p, err := s.plans.Get(tx, in.PlanID)
			if err != nil || !p.Active || (p.LineID != 0 && p.LineID != l.ID) {
				return fault.Invalid("plan_id", "Choose a shift plan of this line.")
			}
			if in.Day.IsZero() {
				return fault.Invalid("day", "Enter the day on which the shift starts.")
			}
			from, to := p.window(in.Day)
			sh.PlanID, sh.Name, sh.Start, sh.End, sh.Pauses = p.ID, p.Name, from.UTC(), to.UTC(), p.pauses(in.Day)
		} else {
			switch {
			case in.Name == "":
				return fault.Invalid("name", "Enter a name, or choose a shift plan.")
			case in.Start.IsZero() || in.End.IsZero():
				return fault.Invalid("start", "Enter start and end, or choose a shift plan.")
			case !in.End.After(in.Start):
				return fault.Invalid("end", "The end must be after the start.")
			case in.End.Sub(in.Start) > maxShift:
				return fault.Invalid("end", "A shift can last at most 16 hours.")
			}
		}
		id, err = s.open(tx, actor, l, sh, in.Job)
		return err
	})
	return id, err
}

func (s *Service) open(tx *store.Tx, actor string, l Line, sh Shift, in JobInput) (int64, error) {
	if sh.Start.After(time.Now()) {
		return 0, fault.Invalid("start", "The shift starts at %s. Open it then, or let the plan open it by itself.", sh.Start.Local().Format("2 Jan 15:04"))
	}
	if x, clash := s.clash(tx, sh); clash {
		return 0, fault.Invalid("line_id", "Line %s already has %s from %s to %s.", l.Code, x.Number(), x.Start.Local().Format("2 Jan 15:04"), x.End.Local().Format("15:04"))
	}
	if err := s.shifts.Insert(tx, &sh); err != nil {
		return 0, err
	}
	in.Start = sh.Start
	j, err := s.addJob(tx, sh, in)
	if err != nil {
		return 0, err
	}
	adopted, err := s.adopt(tx, sh)
	if err != nil {
		return 0, err
	}
	detail := fmt.Sprintf("%s on %s, %s", sh.Name, l.Code, j.Label())
	if adopted > 0 {
		detail += fmt.Sprintf(", took over %d pieces counted before", adopted)
	}
	return sh.ID, s.log.Add(tx, actor, "opened", "shift", sh.ID, detail)
}

func (s *Service) clash(tx *store.Tx, sh Shift) (Shift, bool) {
	return s.shifts.First(tx, func(x Shift) bool {
		return x.ID != sh.ID && x.LineID == sh.LineID && x.Start.Before(sh.End) && sh.Start.Before(x.End)
	})
}

func (s *Service) addJob(tx *store.Tx, sh Shift, in JobInput) (Job, error) {
	p, err := s.products.Get(tx, in.ProductID)
	if err != nil || !p.Active {
		return Job{}, fault.Invalid("product_id", "Choose an active product.")
	}
	j := Job{ShiftID: sh.ID, ProductID: p.ID, Code: p.Code, Name: p.Name, Order: in.Order, Quantity: in.Quantity, Start: in.Start.UTC(), Setup: in.Setup, Cycle: p.Cycle}
	return j, s.jobs.Insert(tx, &j)
}

// ChangeJob starts another product within the shift.
func (s *Service) ChangeJob(actor string, shiftID int64, in JobInput) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, shiftID)
		if err != nil {
			return err
		}
		if sh.Folded {
			return fault.Invalid("", "The minute counts of this shift were summed up at sign-off. Its jobs can no longer change.")
		}
		if in.Start.IsZero() {
			in.Start = time.Now().Truncate(time.Minute)
		}
		if in.Start, err = momentIn(sh, in.Start, "start"); err != nil {
			return err
		}
		for _, j := range s.jobs.List(tx, func(j Job) bool { return j.ShiftID == shiftID }) {
			if !in.Start.After(j.Start) {
				return fault.Invalid("start", "%s started at %s. A new job must start later.", j.Label(), j.Start.Local().Format("15:04"))
			}
		}
		j, err := s.addJob(tx, sh, in)
		if err != nil {
			return err
		}
		if err := s.reassign(tx, sh); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed job", "shift", shiftID, fmt.Sprintf("%s from %s, %d min changeover", j.Label(), j.Start.Local().Format("15:04"), j.Setup))
	})
}

// EditJob corrects order data or the planned cycle of a job. The target of the
// shift follows at once.
func (s *Service) EditJob(actor string, id int64, order string, quantity, setup int64, cycle float64) (int64, error) {
	var shiftID int64
	err := s.db.Update(func(tx *store.Tx) error {
		j, err := s.jobs.Get(tx, id)
		if err != nil {
			return err
		}
		shiftID = j.ShiftID
		if _, err := s.openShift(tx, shiftID); err != nil {
			return err
		}
		detail := fmt.Sprintf("%s: order %q, %d pieces, %d min changeover, %g s for one piece (was %q, %d, %d, %g)",
			j.Code, order, quantity, setup, cycle, j.Order, j.Quantity, j.Setup, j.Cycle)
		j.Order, j.Quantity, j.Setup, j.Cycle = order, quantity, setup, cycle
		if err := s.jobs.Update(tx, &j); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "corrected job", "shift", shiftID, detail)
	})
	return shiftID, err
}

// Job returns one job with its shift.
func (s *Service) Job(id int64) (j Job, sh Shift, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		if j, err = s.jobs.Get(tx, id); err != nil {
			return err
		}
		sh, err = s.shifts.Get(tx, j.ShiftID)
		return err
	})
	return j, sh, err
}

// EditShift changes the crew data and the end of a shift, for overtime or an
// early finish.
func (s *Service) EditShift(actor string, id int64, name, leader string, crew int64, end time.Time) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, id)
		if err != nil {
			return err
		}
		old := sh.End
		sh.Name, sh.Leader, sh.Crew, sh.End = name, leader, crew, end.UTC()
		if !sh.End.After(sh.Start) || sh.End.Sub(sh.Start) > maxShift {
			return fault.Invalid("end", "The end must be after the start and at most 16 hours later.")
		}
		if x, clash := s.clash(tx, sh); clash {
			return fault.Invalid("end", "The time overlaps with %s, which starts at %s.", x.Number(), x.Start.Local().Format("2 Jan 15:04"))
		}
		if _, late := s.jobs.First(tx, func(j Job) bool { return j.ShiftID == id && !j.Start.Before(sh.End) }); late {
			return fault.Invalid("end", "A job of this shift starts after the new end.")
		}
		if _, late := s.losses.First(tx, func(x Loss) bool { return x.ShiftID == id && !x.Hour.Before(sh.End) }); late {
			return fault.Invalid("end", "A loss is recorded after the new end.")
		}
		if sh.Folded && sh.End.Before(old) {
			return fault.Invalid("end", "The minute counts were summed up at sign-off. The shift can only get longer.")
		}
		if err := s.shifts.Update(tx, &sh); err != nil {
			return err
		}
		if !old.Equal(sh.End) {
			if err := s.reassign(tx, sh); err != nil {
				return err
			}
			if _, err := s.adopt(tx, sh); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "changed", "shift", id, fmt.Sprintf("%s, %d people, ends %s", name, crew, sh.End.Local().Format("2 Jan 15:04")))
	})
}

// AddPause adds planned time without production, such as a team meeting or
// planned maintenance. A breakdown is not a planned pause: it must stay visible
// as missed pieces.
func (s *Service) AddPause(actor string, shiftID int64, from time.Time, minutes int64, name string) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, shiftID)
		if err != nil {
			return err
		}
		from = from.UTC()
		if from.Before(sh.Start) || !from.Before(sh.End) {
			return fault.Invalid("from", "The pause must start within the shift.")
		}
		p := Pause{From: from, To: earlier(from.Add(time.Duration(minutes)*time.Minute), sh.End), Name: name, Extra: true, By: actor}
		for _, x := range sh.Pauses {
			if p.From.Before(x.To) && x.From.Before(p.To) {
				return fault.Invalid("from", "%s from %s to %s is already planned.", x.Name, x.From.Local().Format("15:04"), x.To.Local().Format("15:04"))
			}
		}
		sh.Pauses = append(append([]Pause(nil), sh.Pauses...), p)
		sortPauses(sh.Pauses)
		if err := s.shifts.Update(tx, &sh); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "added pause", "shift", shiftID, fmt.Sprintf("%s from %s, %d min", name, from.Local().Format("15:04"), minutes))
	})
}

// RemovePause takes back a pause added during the shift.
func (s *Service) RemovePause(actor string, shiftID, index int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, shiftID)
		if err != nil {
			return err
		}
		if index < 0 || index >= int64(len(sh.Pauses)) || !sh.Pauses[index].Extra {
			return fault.Invalid("", "Only pauses added during the shift can be removed.")
		}
		p := sh.Pauses[index]
		list := append([]Pause(nil), sh.Pauses[:index]...)
		sh.Pauses = append(list, sh.Pauses[index+1:]...)
		if err := s.shifts.Update(tx, &sh); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed pause", "shift", shiftID, p.Name+" from "+p.From.Local().Format("15:04"))
	})
}

// AddLoss explains missed pieces of one hour.
func (s *Service) AddLoss(actor string, l Loss) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, l.ShiftID)
		if err != nil {
			return err
		}
		r, err := s.reasons.Get(tx, l.ReasonID)
		if err != nil || !r.Active {
			return fault.Invalid("reason_id", "Choose an active reason.")
		}
		for _, h := range s.hourRows(tx, sh, time.Now()) {
			if !h.From.Equal(l.Hour) {
				continue
			}
			if h.State == "future" {
				return fault.Invalid("hour", "This hour has not started.")
			}
			if l.Pieces > h.Open() {
				return fault.Invalid("pieces", "The hour from %s has %d missed pieces without a reason, not %d.", h.From.Local().Format("15:04"), h.Open(), l.Pieces)
			}
			l.Hour, l.By = h.From, actor
			if err := s.losses.Insert(tx, &l); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "explained", "shift", sh.ID, fmt.Sprintf("%s: %d pieces, %s %s", h.From.Local().Format("15:04"), l.Pieces, r.Label(), l.Note))
		}
		return fault.Invalid("hour", "Choose an hour of this shift.")
	})
}

// DeleteLoss removes an explanation.
func (s *Service) DeleteLoss(actor string, id int64) (int64, error) {
	var shiftID int64
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.losses.Get(tx, id)
		if err != nil {
			return err
		}
		shiftID = l.ShiftID
		if _, err := s.openShift(tx, shiftID); err != nil {
			return err
		}
		if err := s.losses.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed reason", "shift", shiftID, fmt.Sprintf("%s: %d pieces", l.Hour.Local().Format("15:04"), l.Pieces))
	})
	return shiftID, err
}

// SignOff closes a shift that is over.
func (s *Service) SignOff(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, id)
		if err != nil {
			return err
		}
		now := time.Now()
		if now.Before(sh.End) {
			return fault.Invalid("", "The shift runs until %s. Shorten it first if the crew has finished.", sh.End.Local().Format("15:04"))
		}
		if s.rules(tx).Explain {
			var open []string
			for _, h := range s.hourRows(tx, sh, now) {
				if h.NeedsReason() {
					open = append(open, fmt.Sprintf("%s (%d)", h.From.Local().Format("15:04"), h.Open()))
				}
			}
			if len(open) > 0 {
				return fault.Invalid("", "Missed pieces without a reason: %s.", strings.Join(open, ", "))
			}
		}
		if err := s.fold(tx, sh); err != nil {
			return err
		}
		sh.Closed, sh.Folded, sh.SignBy, sh.SignAt, sh.SignOff = true, true, actor, now.UTC(), note
		if err := s.shifts.Update(tx, &sh); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "signed off", "shift", id, note)
	})
}

// Reopen makes a signed-off shift editable again.
func (s *Service) Reopen(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.shifts.Get(tx, id)
		if err != nil {
			return err
		}
		if !sh.Closed {
			return fault.Invalid("", "The shift is not signed off.")
		}
		sh.Closed, sh.SignBy, sh.SignAt, sh.SignOff = false, "", time.Time{}, ""
		if err := s.shifts.Update(tx, &sh); err != nil {
			return err
		}
		if _, err := s.adopt(tx, sh); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "reopened", "shift", id, reason)
	})
}

// DeleteShift removes a shift that was opened by mistake. Its counts are kept
// on the line, so that the right shift can take them over.
func (s *Service) DeleteShift(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, id)
		if err != nil {
			return err
		}
		if sh.Folded {
			return fault.Invalid("", "A shift that was signed off once cannot be deleted.")
		}
		var good int64
		for _, c := range s.counts.List(tx, func(c Count) bool { return c.ShiftID == id }) {
			good += c.Good
			c.ShiftID, c.JobID = 0, 0
			if err := s.counts.Update(tx, &c); err != nil {
				return err
			}
		}
		for _, j := range s.jobs.List(tx, func(j Job) bool { return j.ShiftID == id }) {
			if err := s.jobs.Delete(tx, j.ID); err != nil {
				return err
			}
		}
		for _, l := range s.losses.List(tx, func(l Loss) bool { return l.ShiftID == id }) {
			if err := s.losses.Delete(tx, l.ID); err != nil {
				return err
			}
		}
		if err := s.shifts.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "deleted", "shift", id, fmt.Sprintf("%s of %s, %d pieces kept on the line", sh.Name, sh.Start.Local().Format("2 Jan 15:04"), good))
	})
}

// OpenDue opens every planned shift that should be running now and has not
// been opened. It repeats the last job of the line.
func (s *Service) OpenDue(actor string) (opened int, err error) {
	now := time.Now()
	var due []Shift
	var jobs []JobInput
	find := func(tx *store.Tx) {
		due, jobs = nil, nil
		for _, l := range s.sortedLines(tx, true) {
			for _, p := range s.plans.List(tx, func(p Plan) bool { return p.Active && p.Auto && (p.LineID == 0 || p.LineID == l.ID) }) {
				for _, day := range []time.Time{now, now.AddDate(0, 0, -1)} {
					from, to := p.window(day)
					if !p.On(from.Weekday()) || now.Before(from) || !now.Before(to) {
						continue
					}
					sh := Shift{LineID: l.ID, PlanID: p.ID, Name: p.Name, Start: from.UTC(), End: to.UTC(), Pauses: p.pauses(day)}
					last, ok := s.lastJob(tx, l.ID)
					if _, clash := s.clash(tx, sh); clash || !ok {
						continue
					}
					due = append(due, sh)
					jobs = append(jobs, JobInput{ProductID: last.ProductID, Order: last.Order, Quantity: last.Quantity})
				}
			}
		}
	}
	// Look first without a write lock: usually there is nothing to do.
	if err := s.db.View(func(tx *store.Tx) error { find(tx); return nil }); err != nil || len(due) == 0 {
		return 0, err
	}
	err = s.db.Update(func(tx *store.Tx) error {
		find(tx)
		for i, sh := range due {
			l, err := s.lines.Get(tx, sh.LineID)
			if err != nil {
				return err
			}
			if _, clash := s.clash(tx, sh); clash {
				continue
			}
			if _, err := s.open(tx, actor, l, sh, jobs[i]); err != nil {
				return err
			}
			opened++
		}
		return nil
	})
	return opened, err
}

// lastJob returns the newest job of a line if its product is still active.
func (s *Service) lastJob(tx *store.Tx, lineID int64) (Job, bool) {
	var best Job
	for _, sh := range s.shifts.List(tx, func(x Shift) bool { return x.LineID == lineID }) {
		for _, j := range s.jobs.List(tx, func(j Job) bool { return j.ShiftID == sh.ID }) {
			if best.ID == 0 || j.Start.After(best.Start) {
				best = j
			}
		}
	}
	p, err := s.products.Get(tx, best.ProductID)
	return best, best.ID != 0 && err == nil && p.Active
}

// Schedule opens planned shifts until ctx ends.
func (s *Service) Schedule(ctx context.Context, log *slog.Logger) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		if _, err := s.OpenDue("schedule"); err != nil {
			log.Warn("planned shifts were not opened", "reason", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// LossRow is a loss with its reason.
type LossRow struct {
	Loss   Loss
	Reason Reason
}

func (s *Service) lossRows(tx *store.Tx, shiftID int64) []LossRow {
	var out []LossRow
	for _, l := range s.losses.List(tx, func(l Loss) bool { return l.ShiftID == shiftID }) {
		r, _ := s.reasons.Get(tx, l.ReasonID)
		out = append(out, LossRow{l, r})
	}
	return out
}

// hourRows builds the hour rows of a shift with their explanations.
func (s *Service) hourRows(tx *store.Tx, sh Shift, now time.Time) []Hour {
	hours, losses := s.calc(tx, sh).hours(now, s.rules(tx)), s.lossRows(tx, sh.ID)
	for i := range hours {
		for _, l := range losses {
			if l.Loss.Hour.Equal(hours[i].From) {
				hours[i].Losses = append(hours[i].Losses, l)
				hours[i].Explained += l.Loss.Pieces
			}
		}
	}
	return hours
}

// JobRow is a job with its own figures.
type JobRow struct {
	Job    Job
	To     time.Time
	Target int64
	Good   int64
	Scrap  int64
}

// ShiftView is everything on a shift page.
type ShiftView struct {
	Shift   Shift
	Line    Line
	Status  Status
	Hours   []Hour
	Jobs    []JobRow
	Order   OrderState
	Open    int // hours that still need a reason
	Entries []Count
	History []audit.Entry
}

// jobRows splits the shift figures by job. Targets are differences of the
// rounded running target, so they add up to the shift target.
func (c calc) jobRows(now time.Time) []JobRow {
	var out []JobRow
	for _, sp := range c.spans {
		to := earlier(sp.To, later(now.UTC(), sp.From))
		r := JobRow{Job: sp.Job, To: sp.To, Target: c.target(to) - c.target(sp.From)}
		for _, n := range c.counts {
			if n.JobID == sp.Job.ID {
				r.Good += n.Good
				r.Scrap += n.Scrap
			}
		}
		out = append(out, r)
	}
	return out
}

// ShiftDetail loads a shift page.
func (s *Service) ShiftDetail(id int64) (ShiftView, error) {
	var v ShiftView
	err := s.db.View(func(tx *store.Tx) error {
		sh, err := s.shifts.Get(tx, id)
		if err != nil {
			return err
		}
		if v.Line, err = s.lines.Get(tx, sh.LineID); err != nil {
			return err
		}
		now, c := time.Now(), s.calc(tx, sh)
		v.Shift, v.Status, v.Hours, v.Jobs = sh, c.status(now, s.rules(tx)), s.hourRows(tx, sh, now), c.jobRows(now)
		for _, h := range v.Hours {
			if h.NeedsReason() {
				v.Open++
			}
		}
		if v.Status.HasJob {
			v.Order = s.order(tx, v.Status.Job, v.Status)
		}
		for i := len(c.counts) - 1; i >= 0 && len(v.Entries) < 12; i-- {
			v.Entries = append(v.Entries, c.counts[i])
		}
		v.History = s.log.For(tx, "shift", id)
		return nil
	})
	return v, err
}

// ShiftSum is a shift with its result.
type ShiftSum struct {
	Shift  Shift
	Line   Line
	Jobs   string
	Target int64
	Good   int64
	Scrap  int64
	Pct    float64
	HasPct bool
	Signal string

	rows []JobRow
}

// Diff is good pieces minus target.
func (r ShiftSum) Diff() int64 { return r.Good - r.Target }

// sums returns the matching shifts with their results, newest first.
func (s *Service) sums(tx *store.Tx, now time.Time, keep func(Shift) bool) []ShiftSum {
	rules := s.rules(tx)
	shifts := s.shifts.List(tx, keep)
	want := map[int64]bool{}
	for _, sh := range shifts {
		want[sh.ID] = true
	}
	jobs, counts := map[int64][]Job{}, map[int64][]Count{}
	for _, j := range s.jobs.List(tx, func(j Job) bool { return want[j.ShiftID] }) {
		jobs[j.ShiftID] = append(jobs[j.ShiftID], j)
	}
	for _, c := range s.counts.List(tx, func(c Count) bool { return want[c.ShiftID] }) {
		counts[c.ShiftID] = append(counts[c.ShiftID], c)
	}
	out := make([]ShiftSum, 0, len(shifts))
	for _, sh := range shifts {
		l, _ := s.lines.Get(tx, sh.LineID)
		c := newCalc(sh, jobs[sh.ID], counts[sh.ID])
		st := c.status(now, rules)
		r := ShiftSum{Shift: sh, Line: l, Target: st.Target, Good: st.Good, Scrap: st.Scrap, Pct: st.Pct, HasPct: st.HasPct, rows: c.jobRows(now)}
		if r.HasPct {
			r.Signal = light(r.Pct, rules)
		}
		var names []string
		for _, sp := range c.spans {
			names = append(names, sp.Job.Label())
		}
		r.Jobs = strings.Join(names, "; ")
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Shift.Start.After(out[j].Shift.Start) })
	return out
}

// Shifts lists shifts. State is "", "open" or "closed".
func (s *Service) Shifts(search, state string, lineID int64) (out []ShiftSum, err error) {
	search = strings.ToLower(strings.TrimSpace(search))
	err = s.db.View(func(tx *store.Tx) error {
		all := s.sums(tx, time.Now(), func(sh Shift) bool {
			return (lineID == 0 || sh.LineID == lineID) && (state == "" || sh.Closed == (state == "closed"))
		})
		for _, r := range all {
			if strings.Contains(strings.ToLower(r.Shift.Number()+" "+r.Shift.Name+" "+r.Line.Label()+" "+r.Jobs+" "+r.Shift.Leader), search) {
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}
