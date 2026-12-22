package domain

import (
	"fmt"
	"math"
	"sort"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/store"
)

// OrderState is the progress of an order over all shifts.
type OrderState struct {
	Has   bool
	Order string
	Want  int64
	Done  int64
	Left  int64
	Pct   float64
	Hours float64 // production hours left at the pace of this shift
	HasH  bool
}

// order adds up the good pieces of the same product and order in every shift.
func (s *Service) order(tx *store.Tx, j Job, st Status) OrderState {
	o := OrderState{Order: j.Order, Want: j.Quantity}
	if j.Quantity <= 0 || j.Order == "" {
		return o
	}
	jobs := map[int64]bool{}
	for _, x := range s.jobs.List(tx, func(x Job) bool { return x.ProductID == j.ProductID && same(x.Order, j.Order) }) {
		jobs[x.ID] = true
	}
	for _, c := range s.counts.List(tx, func(c Count) bool { return jobs[c.JobID] }) {
		o.Done += c.Good
	}
	o.Has, o.Left, o.Pct = true, max(0, o.Want-o.Done), math.Min(100, float64(o.Done)/float64(o.Want)*100)
	if st.Pace > 0 {
		o.Hours, o.HasH = float64(o.Left)/st.Pace, true
	}
	return o
}

// BoardRow is one line on the display.
type BoardRow struct {
	Line     Line
	Shift    Shift
	HasShift bool
	Waiting  int // ended shifts without sign-off
	Status   Status
	Hour     Hour // the running hour
	Hours    []Hour
	Order    OrderState
	Message  string
	Product  Product
}

// board builds the rows of the matching lines. The line shows the running
// shift, or the latest one that is over and not signed off.
func (s *Service) board(tx *store.Tx, now time.Time, keep func(Line) bool) []BoardRow {
	rules := s.rules(tx)
	var out []BoardRow
	for _, l := range s.sortedLines(tx, false) {
		if !keep(l) {
			continue
		}
		row := BoardRow{Line: l, Message: l.MessageAt(now), Status: Status{Signal: SignalNone}}
		for _, sh := range s.shifts.List(tx, func(x Shift) bool { return x.LineID == l.ID && !x.Closed }) {
			if !sh.Running(now) {
				row.Waiting++
			}
			if !row.HasShift || sh.Start.After(row.Shift.Start) {
				row.Shift, row.HasShift = sh, true
			}
		}
		if row.HasShift {
			c := s.calc(tx, row.Shift)
			row.Status, row.Hours = c.status(now, rules), c.hours(now, rules)
			for _, h := range row.Hours {
				if h.State == "running" {
					row.Hour = h
				}
			}
			if row.Status.HasJob {
				row.Order = s.order(tx, row.Status.Job, row.Status)
				row.Product, _ = s.products.Get(tx, row.Status.Job.ProductID)
			}
		}
		out = append(out, row)
	}
	return out
}

// Board is the display of every active line.
type Board struct {
	At           time.Time
	Organisation string
	Rows         []BoardRow
	Running      int
	Stopped      int
	Behind       int
	Waiting      int
	Target       int64
	Good         int64
}

// Board loads the lines, optionally of one area.
func (s *Service) Board(area string) (Board, error) {
	b := Board{At: time.Now()}
	err := s.db.View(func(tx *store.Tx) error {
		b.Organisation = s.rules(tx).Organisation
		b.Rows = s.board(tx, b.At, func(l Line) bool { return l.Active && (area == "" || same(l.Area, area)) })
		return nil
	})
	for _, r := range b.Rows {
		b.Waiting += r.Waiting
		if !r.Shift.Running(b.At) {
			continue
		}
		b.Running++
		b.Target += r.Status.Target
		b.Good += r.Status.Good
		switch r.Status.Signal {
		case SignalStopped:
			b.Stopped++
		case SignalRed, SignalYellow:
			b.Behind++
		}
	}
	return b, err
}

// Display loads one line for its screen.
func (s *Service) Display(id int64) (row BoardRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		if _, err := s.lines.Get(tx, id); err != nil {
			return err
		}
		row = s.board(tx, time.Now(), func(l Line) bool { return l.ID == id })[0]
		return nil
	})
	return row, err
}

// DisplayByCode loads one line for the API.
func (s *Service) DisplayByCode(code string) (row BoardRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		l, err := s.lineByCode(tx, code)
		if err != nil {
			return err
		}
		row = s.board(tx, time.Now(), func(x Line) bool { return x.ID == l.ID })[0]
		return nil
	})
	return row, err
}

// Group is a sum over shifts.
type Group struct {
	Label  string
	Shifts int
	Target int64
	Good   int64
	Scrap  int64
}

// Pct is good / target x 100, and 0 without a target.
func (g Group) Pct() float64 {
	if g.Target <= 0 {
		return 0
	}
	return float64(g.Good) / float64(g.Target) * 100
}

// Diff is good pieces minus target.
func (g Group) Diff() int64 { return g.Good - g.Target }

// ScrapPct is scrap / (good + scrap) x 100.
func (g Group) ScrapPct() float64 {
	if g.Good+g.Scrap <= 0 {
		return 0
	}
	return float64(g.Scrap) / float64(g.Good+g.Scrap) * 100
}

// Report sums up a period.
type Report struct {
	Total     Group
	Lines     []Group
	Products  []Group
	Days      []Group
	Shifts    []ShiftSum
	Losses    []Group // Label = reason, Good = missed pieces
	Missed    int64
	Explained int64
}

// Unexplained is the number of missed pieces without a reason.
func (r Report) Unexplained() int64 { return max(0, r.Missed-r.Explained) }

// Report covers shifts that started from from up to but not including to.
func (s *Service) Report(from, to time.Time, lineID int64) (Report, error) {
	var out Report
	if to.Sub(from) > 366*24*time.Hour {
		return out, fault.Invalid("to", "Choose a period of at most one year.")
	}
	err := s.db.View(func(tx *store.Tx) error {
		now := time.Now()
		out.Shifts = s.sums(tx, now, func(sh Shift) bool {
			return !sh.Start.Before(from) && sh.Start.Before(to) && (lineID == 0 || sh.LineID == lineID)
		})
		lines, products, days, reasons := newGroups(), newGroups(), newGroups(), newGroups()
		out.Total.Label = "Total"
		for _, r := range out.Shifts {
			for _, g := range []*Group{&out.Total, lines.at(r.Line.Label()), days.at(r.Shift.Start.Local().Format("2006-01-02"))} {
				g.Shifts++
				g.Target += r.Target
				g.Good += r.Good
				g.Scrap += r.Scrap
			}
			seen := map[string]bool{}
			for _, j := range r.rows {
				name := label(j.Job.Code, j.Job.Name)
				g := products.at(name)
				if !seen[name] {
					seen[name] = true
					g.Shifts++
				}
				g.Target += j.Target
				g.Good += j.Good
				g.Scrap += j.Scrap
			}
			for _, h := range s.hourRows(tx, r.Shift, now) {
				if h.State != "future" {
					out.Missed += h.Missing
				}
				for _, l := range h.Losses {
					g := reasons.at(l.Reason.Label())
					g.Shifts++
					g.Good += l.Loss.Pieces
					out.Explained += l.Loss.Pieces
				}
			}
		}
		out.Lines, out.Products, out.Days, out.Losses = lines.byLabel(), products.byLabel(), days.byLabel(), reasons.list
		sort.SliceStable(out.Losses, func(i, j int) bool { return out.Losses[i].Good > out.Losses[j].Good })
		return nil
	})
	return out, err
}

// groups keeps sums by label in order of appearance.
type groups struct {
	list  []Group
	index map[string]int
}

func newGroups() *groups { return &groups{index: map[string]int{}} }

func (g *groups) at(label string) *Group {
	i, ok := g.index[label]
	if !ok {
		i = len(g.list)
		g.index[label] = i
		g.list = append(g.list, Group{Label: label})
	}
	return &g.list[i]
}

func (g *groups) byLabel() []Group {
	sort.SliceStable(g.list, func(i, j int) bool { return g.list[i].Label < g.list[j].Label })
	return g.list
}

// TextLine is a fixed-width line for simple LED displays that show plain text:
// target, actual, difference and percent.
func (r BoardRow) TextLine() string {
	pct := "---"
	if r.Status.HasPct {
		pct = fmt.Sprintf("%3.0f", math.Min(999, r.Status.Pct))
	}
	return fmt.Sprintf("T%06d A%06d D%+07d P%s %s", r.Status.Target, max(0, r.Status.Good), r.Status.Diff, pct, r.Status.Signal)
}
