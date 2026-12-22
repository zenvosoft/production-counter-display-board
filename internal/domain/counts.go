package domain

import (
	"fmt"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/store"
)

// A controller may send buffered counts, but not without limit, and its clock
// may be a little ahead.
const (
	maxLate  = 7 * 24 * time.Hour
	maxAhead = 2 * time.Minute
)

func checkTime(at time.Time) (time.Time, error) {
	now := time.Now().UTC()
	switch {
	case at.IsZero():
		return now, nil
	case at.After(now.Add(maxAhead)):
		return at, fault.Invalid("at", "The time is in the future. Check the clock of the controller.")
	case at.After(now):
		return now, nil
	case now.Sub(at) > maxLate:
		return at, fault.Invalid("at", "The time is more than 7 days ago.")
	}
	return at.UTC(), nil
}

// shiftAt finds the open shift of a line that covers the moment.
func (s *Service) shiftAt(tx *store.Tx, lineID int64, at time.Time) (Shift, bool) {
	return s.shifts.First(tx, func(x Shift) bool {
		return x.LineID == lineID && !x.Closed && !at.Before(x.Start) && at.Before(x.End)
	})
}

// jobAt returns the job that was running at the moment.
func (s *Service) jobAt(tx *store.Tx, shiftID int64, at time.Time) Job {
	sp, _ := newCalc(Shift{}, s.jobs.List(tx, func(j Job) bool { return j.ShiftID == shiftID }), nil).spanAt(at)
	return sp.Job
}

// add books pieces to the shift and job of the moment. Machine counts in the
// same minute share one record.
func (s *Service) add(tx *store.Tx, c Count, at time.Time) (Count, error) {
	c.Minute, c.LastAt = at.Truncate(time.Minute), at
	if sh, ok := s.shiftAt(tx, c.LineID, at); ok {
		c.ShiftID, c.JobID = sh.ID, s.jobAt(tx, sh.ID, at).ID
	}
	if c.Source == FromMachine {
		if old, ok := s.counts.First(tx, func(x Count) bool {
			return x.LineID == c.LineID && x.Source == FromMachine && x.ShiftID == c.ShiftID && x.JobID == c.JobID && x.Minute.Equal(c.Minute)
		}); ok {
			old.Good += c.Good
			old.Scrap += c.Scrap
			old.LastAt = later(old.LastAt, at)
			return old, s.counts.Update(tx, &old)
		}
	}
	return c, s.counts.Insert(tx, &c)
}

func (s *Service) lineByCode(tx *store.Tx, code string) (Line, error) {
	l, ok := s.lines.First(tx, func(l Line) bool { return same(l.Code, code) })
	if !ok {
		return l, store.ErrNotFound
	}
	if !l.Active {
		return l, fault.Invalid("line", "Line %s is not active.", l.Code)
	}
	return l, nil
}

// Pulse books finished pieces reported by a controller. Good is given in
// pulses and multiplied by the pieces per pulse of the line.
func (s *Service) Pulse(actor, code string, good, scrap int64, at time.Time) (BoardRow, error) {
	if good < 0 || scrap < 0 || good+scrap == 0 {
		return BoardRow{}, fault.Invalid("good", "Send good or scrap as a number above 0.")
	}
	at, err := checkTime(at)
	if err != nil {
		return BoardRow{}, err
	}
	return s.machine(code, func(tx *store.Tx, l Line) error {
		if good > l.MaxJump || scrap > l.MaxJump {
			return fault.Invalid("good", "More than %d in one message is not believable for line %s.", l.MaxJump, l.Code)
		}
		_, err := s.add(tx, Count{LineID: l.ID, Good: good * l.PerPulse, Scrap: scrap, Source: FromMachine, By: actor}, at)
		return err
	})
}

// Total books the difference to the last reading of a machine counter that
// only goes up. The first reading sets the start value. A smaller reading is a
// rollover when the line has a counter range, and a reset to 0 otherwise.
func (s *Service) Total(actor, code string, total int64, at time.Time) (row BoardRow, added int64, note string, err error) {
	if total < 0 {
		return row, 0, "", fault.Invalid("total", "The counter value cannot be negative.")
	}
	at, err = checkTime(at)
	if err != nil {
		return row, 0, "", err
	}
	row, err = s.machine(code, func(tx *store.Tx, l Line) error {
		if l.Rollover > 0 && total >= l.Rollover {
			return fault.Invalid("total", "The counter of line %s ends at %d.", l.Code, l.Rollover-1)
		}
		first := l.LastTotalAt.IsZero()
		if !first && at.Before(l.LastTotalAt) {
			return fault.Invalid("at", "This reading is older than the last one.")
		}
		step := total - l.LastTotal
		switch {
		case first:
			step, note = 0, "start value stored"
		case step < 0 && l.Rollover > 0:
			step, note = step+l.Rollover, "counter rolled over"
		case step < 0:
			step, note = total, "counter was reset"
		}
		if step > l.MaxJump {
			return fault.Invalid("total", "A step of %d is not believable for line %s (limit %d). A shift leader can set a new start value on the line page.", step, l.Code, l.MaxJump)
		}
		l.LastTotal, l.LastTotalAt = total, at
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		added = step * l.PerPulse
		if note != "" {
			if err := s.log.Add(tx, actor, "counter", "line", l.ID, fmt.Sprintf("%s at %d", note, total)); err != nil {
				return err
			}
		}
		if added == 0 {
			return nil
		}
		_, err := s.add(tx, Count{LineID: l.ID, Good: added, Source: FromMachine, By: actor}, at)
		return err
	})
	return row, added, note, err
}

// machine runs a counting transaction and returns the new board row.
func (s *Service) machine(code string, fn func(tx *store.Tx, l Line) error) (row BoardRow, err error) {
	err = s.db.Update(func(tx *store.Tx) error {
		l, err := s.lineByCode(tx, code)
		if err != nil {
			return err
		}
		if err := fn(tx, l); err != nil {
			return err
		}
		row = s.board(tx, time.Now(), func(x Line) bool { return x.ID == l.ID })[0]
		return nil
	})
	return row, err
}

// ResetCounter forgets the last counter reading, so that the next one becomes
// the new start value.
func (s *Service) ResetCounter(actor string, lineID int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, lineID)
		if err != nil {
			return err
		}
		was := l.LastTotal
		l.LastTotal, l.LastTotalAt = 0, time.Time{}
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "reset counter", "line", lineID, fmt.Sprintf("Last reading was %d", was))
	})
}

// openShift loads a shift that can still be changed.
func (s *Service) openShift(tx *store.Tx, id int64) (Shift, error) {
	sh, err := s.shifts.Get(tx, id)
	if err != nil {
		return sh, err
	}
	if sh.Closed {
		return sh, fault.Invalid("", "%s is signed off and can no longer be changed. A shift leader can reopen it.", sh.Number())
	}
	return sh, nil
}

// momentIn checks that a manual entry lies inside the worked part of a shift.
func momentIn(sh Shift, at time.Time, field string) (time.Time, error) {
	now := time.Now().UTC()
	if at.IsZero() {
		at = now
		if !at.Before(sh.End) {
			at = sh.End.Add(-time.Minute)
		}
	}
	at = at.UTC()
	switch {
	case at.After(now):
		return at, fault.Invalid(field, "The time is in the future.")
	case at.Before(sh.Start) || !at.Before(sh.End):
		return at, fault.Invalid(field, "The time is outside the shift.")
	}
	return at, nil
}

// CountByHand books pieces counted by a person.
func (s *Service) CountByHand(actor string, shiftID, good, scrap int64, at time.Time, note string) error {
	if good < 0 || scrap < 0 || good+scrap == 0 {
		return fault.Invalid("good", "Enter the number of good or scrapped pieces.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, shiftID)
		if err != nil {
			return err
		}
		if at, err = momentIn(sh, at, "at"); err != nil {
			return err
		}
		if _, err := s.add(tx, Count{LineID: sh.LineID, Good: good, Scrap: scrap, Source: FromPerson, By: actor, Note: note}, at); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "counted", "shift", shiftID, fmt.Sprintf("%d good, %d scrap at %s", good, scrap, at.Local().Format("15:04")))
	})
}

// Correct changes the count of one hour up or down, or moves good pieces to
// scrap with good = -n and scrap = n. No hour can go below zero.
func (s *Service) Correct(actor string, shiftID, good, scrap int64, at time.Time, reason string) error {
	if good == 0 && scrap == 0 {
		return fault.Invalid("good", "Enter the change, for example -4.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		sh, err := s.openShift(tx, shiftID)
		if err != nil {
			return err
		}
		if at, err = momentIn(sh, at, "at"); err != nil {
			return err
		}
		c := s.calc(tx, sh)
		for _, e := range c.edges() {
			if at.Before(e[0]) || !at.Before(e[1]) {
				continue
			}
			if g, n := c.sum(e[0], e[1]); g+good < 0 || n+scrap < 0 {
				return fault.Invalid("good", "The hour from %s has %d good and %d scrapped pieces. It cannot go below zero.", e[0].Local().Format("15:04"), g, n)
			}
		}
		if _, err := s.add(tx, Count{LineID: sh.LineID, Good: good, Scrap: scrap, Source: FromCorrection, By: actor, Note: reason}, at); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "corrected count", "shift", shiftID, fmt.Sprintf("%+d good, %+d scrap at %s: %s", good, scrap, at.Local().Format("15:04"), reason))
	})
}

// adopt books counts that were waiting without a shift.
func (s *Service) adopt(tx *store.Tx, sh Shift) (int64, error) {
	good := int64(0)
	for _, c := range s.counts.List(tx, func(c Count) bool {
		return c.LineID == sh.LineID && c.ShiftID == 0 && !c.Minute.Before(sh.Start) && c.Minute.Before(sh.End)
	}) {
		c.ShiftID, c.JobID = sh.ID, s.jobAt(tx, sh.ID, c.Minute).ID
		good += c.Good
		if err := s.counts.Update(tx, &c); err != nil {
			return good, err
		}
	}
	return good, nil
}

// reassign gives every count of a shift to the job that ran at its time, and
// frees counts that are no longer inside the shift.
func (s *Service) reassign(tx *store.Tx, sh Shift) error {
	for _, c := range s.counts.List(tx, func(c Count) bool { return c.ShiftID == sh.ID }) {
		job, shift := s.jobAt(tx, sh.ID, c.Minute).ID, sh.ID
		if !c.Minute.Before(sh.End) {
			job, shift = 0, 0
		}
		if job == c.JobID && shift == c.ShiftID {
			continue
		}
		c.JobID, c.ShiftID = job, shift
		if err := s.counts.Update(tx, &c); err != nil {
			return err
		}
	}
	return nil
}

// fold replaces the minute records of a signed-off shift by one record for
// each hour and job, which keeps the data small for years.
func (s *Service) fold(tx *store.Tx, sh Shift) error {
	c := s.calc(tx, sh)
	type key struct {
		hour time.Time
		job  int64
	}
	sums := map[key]*Count{}
	var order []key
	for _, n := range c.counts {
		k := key{c.hourStart(n.Minute), n.JobID}
		if sums[k] == nil {
			sums[k] = &Count{LineID: sh.LineID, ShiftID: sh.ID, JobID: n.JobID, Minute: n.Minute, Source: "hour total", By: n.By}
			order = append(order, k)
		}
		t := sums[k]
		t.Good += n.Good
		t.Scrap += n.Scrap
		t.Minute = earlier(t.Minute, n.Minute)
		t.LastAt = later(t.LastAt, n.LastAt)
		if t.By != n.By {
			t.By = "several"
		}
		if err := s.counts.Delete(tx, n.ID); err != nil {
			return err
		}
	}
	for _, k := range order {
		if err := s.counts.Insert(tx, sums[k]); err != nil {
			return err
		}
	}
	return nil
}
