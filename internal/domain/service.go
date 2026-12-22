package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/platform/audit"
	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/store"
)

// Service is the entry point to all board operations.
type Service struct {
	db       *store.DB
	log      *audit.Log
	settings *store.Table[Settings, *Settings]
	lines    *store.Table[Line, *Line]
	products *store.Table[Product, *Product]
	plans    *store.Table[Plan, *Plan]
	shifts   *store.Table[Shift, *Shift]
	jobs     *store.Table[Job, *Job]
	counts   *store.Table[Count, *Count]
	reasons  *store.Table[Reason, *Reason]
	losses   *store.Table[Loss, *Loss]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db:       db,
		log:      log,
		settings: store.NewTable[Settings](db, "settings"),
		lines:    store.NewTable[Line](db, "lines"),
		products: store.NewTable[Product](db, "products"),
		plans:    store.NewTable[Plan](db, "plans"),
		shifts:   store.NewTable[Shift](db, "shifts"),
		jobs:     store.NewTable[Job](db, "jobs"),
		counts:   store.NewTable[Count](db, "counts"),
		reasons:  store.NewTable[Reason](db, "reasons"),
		losses:   store.NewTable[Loss](db, "losses"),
	}
}

func (s *Service) rules(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return defaults()
}

// Settings returns the display rules.
func (s *Service) Settings() (v Settings, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		v = s.rules(tx)
		return nil
	})
	return v, err
}

// SaveSettings replaces the display rules.
func (s *Service) SaveSettings(actor string, v Settings) error {
	if v.YellowPct >= v.GreenPct {
		return fault.Invalid("yellow_pct", "The yellow limit must be below the green limit.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		old, exists := s.settings.First(tx, nil)
		v.Meta = old.Meta
		save := s.settings.Insert
		if exists {
			save = s.settings.Update
		}
		if err := save(tx, &v); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", v.ID,
			fmt.Sprintf("Green from %g%%, yellow from %g%%, stopped after %g cycles or %d s", v.GreenPct, v.YellowPct, v.StopFactor, v.StopSeconds))
	})
}

// SaveLine adds a line when l.ID is zero and changes it otherwise.
func (s *Service) SaveLine(actor string, l Line) (int64, error) {
	if l.Rollover > 0 && l.MaxJump >= l.Rollover {
		return 0, fault.Invalid("max_jump", "The largest step must be smaller than the counter range.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.lines.First(tx, func(x Line) bool { return x.ID != l.ID && same(x.Code, l.Code) }); dup {
			return fault.Invalid("code", "Line %s already exists.", l.Code)
		}
		if l.ID == 0 {
			l.Active = true
			if err := s.lines.Insert(tx, &l); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "line", l.ID, l.Label())
		}
		old, err := s.lines.Get(tx, l.ID)
		if err != nil {
			return err
		}
		if !l.Active {
			if _, open := s.shifts.First(tx, func(x Shift) bool { return x.LineID == l.ID && !x.Closed }); open {
				return fault.Invalid("active", "Sign off the open shifts of this line before you deactivate it.")
			}
		}
		l.Meta, l.LastTotal, l.LastTotalAt = old.Meta, old.LastTotal, old.LastTotalAt
		l.Message, l.MessageKind, l.MessageUntil, l.MessageBy = old.Message, old.MessageKind, old.MessageUntil, old.MessageBy
		if l.Rollover > 0 && l.LastTotal >= l.Rollover {
			l.LastTotal, l.LastTotalAt = 0, time.Time{} // the old reading is impossible now: take a new start value
		}
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "line", l.ID, l.Label())
	})
	return l.ID, err
}

// SetMessage shows or clears a message on the display of a line.
func (s *Service) SetMessage(actor string, id int64, text, kind string, until time.Time) error {
	if text != "" && !until.IsZero() && !until.After(time.Now()) {
		return fault.Invalid("until", "The end of the message is in the past.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, id)
		if err != nil {
			return err
		}
		l.Message, l.MessageKind, l.MessageUntil, l.MessageBy = text, kind, until.UTC(), actor
		action := "showed message"
		if text == "" {
			action, l.MessageUntil, l.MessageBy = "cleared message", time.Time{}, ""
		} else if until.IsZero() {
			l.MessageUntil = time.Time{}
		}
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "line", id, text)
	})
}

// Lines lists lines by code.
func (s *Service) Lines(activeOnly bool) (out []Line, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out = s.sortedLines(tx, activeOnly)
		return nil
	})
	return out, err
}

func (s *Service) sortedLines(tx *store.Tx, activeOnly bool) []Line {
	out := s.lines.List(tx, func(l Line) bool { return !activeOnly || l.Active })
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out
}

// LineView is everything on a line page.
type LineView struct {
	Line    Line
	Board   BoardRow
	Loose   int64 // good pieces counted while no shift was open
	LooseNo int64 // scrap in the same time
	LooseAt time.Time
	Shifts  []ShiftSum
	History []audit.Entry
}

// LineDetail loads a line page.
func (s *Service) LineDetail(id int64) (LineView, error) {
	var v LineView
	err := s.db.View(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, id)
		if err != nil {
			return err
		}
		v.Line = l
		now := time.Now()
		if rows := s.board(tx, now, func(x Line) bool { return x.ID == id }); len(rows) > 0 {
			v.Board = rows[0]
		}
		for _, c := range s.counts.List(tx, func(c Count) bool { return c.LineID == id && c.ShiftID == 0 }) {
			v.Loose += c.Good
			v.LooseNo += c.Scrap
			v.LooseAt = later(v.LooseAt, c.LastAt)
		}
		v.Shifts = s.sums(tx, now, func(sh Shift) bool { return sh.LineID == id })
		v.Shifts = v.Shifts[:min(len(v.Shifts), 10)]
		v.History = s.log.For(tx, "line", id)
		return nil
	})
	return v, err
}

// DiscardLoose removes counts that no shift covered, e.g. from a test run.
func (s *Service) DiscardLoose(actor string, lineID int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, err := s.lines.Get(tx, lineID); err != nil {
			return err
		}
		var good, scrap int64
		list := s.counts.List(tx, func(c Count) bool { return c.LineID == lineID && c.ShiftID == 0 })
		if len(list) == 0 {
			return fault.Invalid("", "There are no counts outside a shift.")
		}
		for _, c := range list {
			good, scrap = good+c.Good, scrap+c.Scrap
			if err := s.counts.Delete(tx, c.ID); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "discarded counts", "line", lineID, fmt.Sprintf("%d good, %d scrap outside a shift: %s", good, scrap, reason))
	})
}

// SaveProduct adds a product when p.ID is zero and changes it otherwise.
func (s *Service) SaveProduct(actor string, p Product) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.products.First(tx, func(x Product) bool { return x.ID != p.ID && same(x.Code, p.Code) }); dup {
			return fault.Invalid("code", "Product %s already exists.", p.Code)
		}
		detail := fmt.Sprintf("%s, %g s for one piece", p.Label(), p.Cycle)
		if p.ID == 0 {
			p.Active = true
			if err := s.products.Insert(tx, &p); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "product", p.ID, detail)
		}
		old, err := s.products.Get(tx, p.ID)
		if err != nil {
			return err
		}
		p.Meta = old.Meta
		if old.Cycle != p.Cycle {
			detail += fmt.Sprintf(" (was %g s)", old.Cycle)
		}
		if err := s.products.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "product", p.ID, detail)
	})
}

// Products lists products matching a search, by code.
func (s *Service) Products(search string, activeOnly bool) (out []Product, err error) {
	search = strings.ToLower(strings.TrimSpace(search))
	err = s.db.View(func(tx *store.Tx) error {
		out = s.products.List(tx, func(p Product) bool {
			return (!activeOnly || p.Active) && strings.Contains(strings.ToLower(p.Label()), search)
		})
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// Product returns one product.
func (s *Service) Product(id int64) (p Product, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		p, err = s.products.Get(tx, id)
		return err
	})
	return p, err
}

// SaveReason adds a loss reason when r.ID is zero and changes it otherwise.
func (s *Service) SaveReason(actor string, r Reason) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.reasons.First(tx, func(x Reason) bool { return x.ID != r.ID && same(x.Code, r.Code) }); dup {
			return fault.Invalid("code", "Reason %s already exists.", r.Code)
		}
		if r.ID == 0 {
			r.Active = true
			if err := s.reasons.Insert(tx, &r); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "reason", r.ID, r.Label())
		}
		old, err := s.reasons.Get(tx, r.ID)
		if err != nil {
			return err
		}
		r.Meta = old.Meta
		if err := s.reasons.Update(tx, &r); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "reason", r.ID, r.Label())
	})
}

// Reasons lists loss reasons by code.
func (s *Service) Reasons(activeOnly bool) (out []Reason, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out = s.reasons.List(tx, func(r Reason) bool { return !activeOnly || r.Active })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// Reason returns one loss reason.
func (s *Service) Reason(id int64) (r Reason, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		r, err = s.reasons.Get(tx, id)
		return err
	})
	return r, err
}

// SavePlan adds a shift plan when p.ID is zero and changes it otherwise.
// Shifts that are already open keep the times they were opened with.
func (s *Service) SavePlan(actor string, p Plan) error {
	if p.Days == "" {
		return fault.Invalid("days", "Choose at least one weekday.")
	}
	for field, v := range map[string]string{"start": p.Start, "end": p.End} {
		if _, _, ok := parseClock(v); !ok {
			return fault.Invalid(field, "Write the time as 06:00.")
		}
	}
	if p.Start == p.End {
		return fault.Invalid("end", "Start and end are the same time.")
	}
	day := time.Date(2026, 1, 5, 0, 0, 0, 0, time.Local)
	from, to := p.window(day)
	if to.Sub(from) > maxShift {
		return fault.Invalid("end", "A shift can last at most 16 hours.")
	}
	if len(p.pauses(day)) != len(p.Breaks) {
		return fault.Invalid("breaks", "Every break must start within the shift.")
	}
	if worked(from.UTC(), to.UTC(), p.pauses(day)) == 0 {
		return fault.Invalid("breaks", "The breaks cover the whole shift.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		if p.LineID != 0 {
			if _, err := s.lines.Get(tx, p.LineID); err != nil {
				return fault.Invalid("line_id", "Choose a line from the list.")
			}
		}
		for _, x := range s.plans.List(tx, func(x Plan) bool {
			return x.ID != p.ID && x.Active && x.Auto && p.Auto && (p.Active || p.ID == 0) && (x.LineID == 0 || p.LineID == 0 || x.LineID == p.LineID)
		}) {
			if plansOverlap(p, x) {
				return fault.Invalid("auto", "This plan would open at the same time as %s (%s).", x.Name, x.Hours())
			}
		}
		if p.ID == 0 {
			p.Active = true
			if err := s.plans.Insert(tx, &p); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "plan", p.ID, p.Name+", "+p.Hours())
		}
		old, err := s.plans.Get(tx, p.ID)
		if err != nil {
			return err
		}
		p.Meta = old.Meta
		if err := s.plans.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "plan", p.ID, p.Name+", "+p.Hours())
	})
}

// plansOverlap compares two plans over one week and the day after it.
func plansOverlap(a, b Plan) bool {
	week := time.Date(2026, 1, 5, 0, 0, 0, 0, time.Local) // a Monday
	for i := 0; i < 8; i++ {
		for j := 0; j < 8; j++ {
			da, db := week.AddDate(0, 0, i), week.AddDate(0, 0, j)
			if !a.On(da.Weekday()) || !b.On(db.Weekday()) {
				continue
			}
			as, ae := a.window(da)
			bs, be := b.window(db)
			if as.Before(be) && bs.Before(ae) {
				return true
			}
		}
	}
	return false
}

// PlanRow is a shift plan in a list.
type PlanRow struct {
	Plan Plan
	Line string
}

// Plans lists shift plans by start time.
func (s *Service) Plans(activeOnly bool) (out []PlanRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		for _, p := range s.plans.List(tx, func(p Plan) bool { return !activeOnly || p.Active }) {
			row := PlanRow{Plan: p, Line: "All lines"}
			if p.LineID != 0 {
				l, err := s.lines.Get(tx, p.LineID)
				if err != nil {
					return err
				}
				row.Line = l.Code
			}
			out = append(out, row)
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Plan.Start < out[j].Plan.Start })
	return out, err
}

// Plan returns one shift plan.
func (s *Service) Plan(id int64) (p Plan, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		p, err = s.plans.Get(tx, id)
		return err
	})
	return p, err
}
