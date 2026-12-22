package domain

import (
	"math"
	"sort"
	"time"
)

// Signals shown on the display.
const (
	SignalNone    = "none"    // no shift
	SignalBreak   = "break"   // planned pause or changeover
	SignalStopped = "stopped" // no piece for too long
	SignalGreen   = "green"
	SignalYellow  = "yellow"
	SignalRed     = "red"
	SignalStart   = "start" // shift runs, target still zero
)

// SignalText is the word on the display.
func SignalText(s string) string {
	switch s {
	case SignalNone:
		return "No shift"
	case SignalBreak:
		return "Planned pause"
	case SignalStopped:
		return "Stopped"
	case SignalGreen:
		return "On target"
	case SignalYellow:
		return "Slightly behind"
	case SignalRed:
		return "Behind"
	}
	return "Starting"
}

// worked returns the time between from and to that is not covered by a pause.
// Overlapping pauses are subtracted once.
func worked(from, to time.Time, pauses []Pause) time.Duration {
	if !to.After(from) {
		return 0
	}
	list := append([]Pause(nil), pauses...)
	sortPauses(list)
	total, at := time.Duration(0), from
	for _, p := range list {
		a, b := later(p.From, at), earlier(p.To, to)
		if !b.After(a) {
			continue
		}
		total += a.Sub(at)
		at = b
	}
	return total + to.Sub(at)
}

// span is one job with its limits inside the shift.
type span struct {
	Job  Job
	From time.Time
	To   time.Time
}

// calc holds everything needed to calculate one shift.
type calc struct {
	shift  Shift
	spans  []span
	pauses []Pause // plan, extra pauses and planned changeovers
	counts []Count
}

func newCalc(sh Shift, jobs []Job, counts []Count) calc {
	c := calc{shift: sh, counts: counts, pauses: append([]Pause(nil), sh.Pauses...)}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].Start.Before(jobs[j].Start) })
	for i, j := range jobs {
		sp := span{Job: j, From: j.Start, To: sh.End}
		if i+1 < len(jobs) {
			sp.To = jobs[i+1].Start
		}
		if j.Setup > 0 {
			c.pauses = append(c.pauses, Pause{From: j.Start, To: earlier(j.Start.Add(time.Duration(j.Setup)*time.Minute), sp.To), Name: "Changeover"})
		}
		c.spans = append(c.spans, sp)
	}
	return c
}

// exact is the unrounded target at a moment:
// sum over jobs of worked time / planned time for one piece.
func (c calc) exact(at time.Time) float64 {
	sum := 0.0
	for _, sp := range c.spans {
		if sp.Job.Cycle > 0 {
			sum += worked(sp.From, earlier(sp.To, at), c.pauses).Seconds() / sp.Job.Cycle
		}
	}
	return sum
}

// target counts whole pieces only: a piece is due when its time has passed.
func (c calc) target(at time.Time) int64 { return int64(math.Floor(c.exact(at) + 1e-6)) }

func (c calc) sum(from, to time.Time) (good, scrap int64) {
	for _, n := range c.counts {
		if !n.Minute.Before(from) && n.Minute.Before(to) {
			good += n.Good
			scrap += n.Scrap
		}
	}
	return good, scrap
}

func (c calc) spanAt(at time.Time) (span, bool) {
	for i := len(c.spans) - 1; i >= 0; i-- {
		if !at.Before(c.spans[i].From) {
			return c.spans[i], true
		}
	}
	if len(c.spans) > 0 {
		return c.spans[0], true
	}
	return span{}, false
}

func (c calc) pauseAt(at time.Time) (Pause, bool) {
	for _, p := range c.pauses {
		if !at.Before(p.From) && at.Before(p.To) {
			return p, true
		}
	}
	return Pause{}, false
}

// Status is the state of a line at one moment.
type Status struct {
	At       time.Time
	Signal   string
	Target   int64 // due by now
	Planned  int64 // due at the end of the shift
	Good     int64
	Scrap    int64
	Diff     int64   // Good - Target
	Pct      float64 // Good / Target x 100
	HasPct   bool
	Forecast int64 // good pieces at the end of the shift at the pace so far
	Pace     float64
	Needed   float64 // pieces an hour needed from now to reach Planned
	HasNeed  bool
	LastAt   time.Time     // last piece
	Silent   time.Duration // worked time since then
	Limit    time.Duration // silence that counts as stopped
	Pause    Pause
	Job      Job
	HasJob   bool
}

// SignalText is the word on the display.
func (s Status) SignalText() string { return SignalText(s.Signal) }

// Size makes long numbers smaller, so that they still fit on the screen.
func (s Status) Size() string {
	switch n := max(s.Target, s.Good, -s.Diff*10, s.Diff*10); {
	case n >= 100000:
		return "tiny"
	case n >= 10000:
		return "small"
	case n >= 1000:
		return "mid"
	}
	return "big"
}

func light(pct float64, r Settings) string {
	switch {
	case pct >= r.GreenPct:
		return SignalGreen
	case pct >= r.YellowPct:
		return SignalYellow
	}
	return SignalRed
}

func (c calc) status(now time.Time, r Settings) Status {
	at := later(c.shift.Start, earlier(now, c.shift.End))
	s := Status{At: at, Target: c.target(at), Planned: c.target(c.shift.End)}
	s.Good, s.Scrap = c.sum(c.shift.Start, c.shift.End)
	s.Diff = s.Good - s.Target
	if s.Target > 0 {
		s.Pct, s.HasPct = float64(s.Good)/float64(s.Target)*100, true
	}
	done, left := worked(c.shift.Start, at, c.pauses), worked(at, c.shift.End, c.pauses)
	if done > 0 {
		s.Pace = float64(s.Good) / done.Hours()
	}
	s.Forecast = s.Good + int64(math.Floor(s.Pace*left.Hours()+1e-6))
	if left > 0 {
		s.Needed, s.HasNeed = math.Max(0, float64(s.Planned-s.Good))/left.Hours(), true
	}
	for _, n := range c.counts {
		if n.Good > 0 && n.Source != FromCorrection {
			s.LastAt = later(s.LastAt, n.LastAt)
		}
	}
	if sp, ok := c.spanAt(at); ok {
		s.Job, s.HasJob = sp.Job, true
		s.Limit = max(time.Duration(sp.Job.Cycle*r.StopFactor*float64(time.Second)), time.Duration(r.StopSeconds)*time.Second)
		s.Silent = worked(later(s.LastAt, sp.From), at, c.pauses)
	}
	pause, paused := c.pauseAt(at)
	switch {
	case !c.shift.Running(now):
		s.Signal = SignalNone
		if s.HasPct {
			s.Signal = light(s.Pct, r)
		}
	case paused:
		s.Signal, s.Pause = SignalBreak, pause
	case s.HasJob && s.Silent >= s.Limit:
		s.Signal = SignalStopped
	case s.HasPct:
		s.Signal = light(s.Pct, r)
	default:
		s.Signal = SignalStart
	}
	return s
}

// Hour is one row of the hour-by-hour board.
type Hour struct {
	From      time.Time
	To        time.Time
	State     string // "future", "running" or "done"
	Target    int64
	Good      int64
	Scrap     int64
	CumTarget int64
	CumGood   int64
	Pct       float64
	HasPct    bool
	Signal    string
	Missing   int64 // Target - Good, never negative
	Explained int64
	Losses    []LossRow
	Pauses    string
}

// Open is the number of missed pieces without a reason.
func (h Hour) Open() int64 { return max(0, h.Missing-h.Explained) }

// CumDiff is the running difference.
func (h Hour) CumDiff() int64 { return h.CumGood - h.CumTarget }

// NeedsReason tells whether the hour was missed badly enough to be explained.
func (h Hour) NeedsReason() bool {
	return h.State == "done" && h.HasPct && h.Signal != SignalGreen && h.Open() > 0
}

// hourStart returns the start of the row that contains the moment. Rows break
// on the full hour of the local clock; the first and last may be shorter.
func (c calc) hourStart(at time.Time) time.Time {
	for _, h := range c.edges() {
		if !at.Before(h[0]) && at.Before(h[1]) {
			return h[0]
		}
	}
	return time.Time{}
}

func (c calc) edges() [][2]time.Time {
	var out [][2]time.Time
	for from := c.shift.Start; from.Before(c.shift.End); {
		l := from.Local()
		// Going through the minutes keeps this right in zones with half-hour offsets.
		to := from.Add(time.Duration(60-l.Minute())*time.Minute - time.Duration(l.Second())*time.Second)
		to = earlier(to, c.shift.End)
		out = append(out, [2]time.Time{from.UTC(), to.UTC()})
		from = to
	}
	return out
}

// hours builds the board. Each hourly target is the difference of two rounded
// running targets, so the rows always add up to the shift target.
func (c calc) hours(now time.Time, r Settings) []Hour {
	var out []Hour
	cumGood, before := int64(0), int64(0)
	for _, e := range c.edges() {
		h := Hour{From: e[0], To: e[1], State: "done"}
		if now.Before(e[0]) {
			h.State = "future"
		} else if now.Before(e[1]) {
			h.State = "running"
		}
		until := e[1]
		if h.State == "running" {
			until = now
		}
		h.CumTarget = c.target(until)
		h.Target = h.CumTarget - before
		before = h.CumTarget
		h.Good, h.Scrap = c.sum(e[0], e[1])

		cumGood += h.Good
		h.CumGood = cumGood
		if h.Target > 0 {
			h.Pct, h.HasPct = float64(h.Good)/float64(h.Target)*100, true
			h.Signal = light(h.Pct, r)
		}
		if h.State != "future" {
			h.Missing = max(0, h.Target-h.Good)
		}
		for _, p := range c.pauses {
			if p.From.Before(e[1]) && p.To.After(e[0]) {
				if h.Pauses != "" {
					h.Pauses += ", "
				}
				h.Pauses += p.Name + " " + p.From.Local().Format("15:04") + "–" + p.To.Local().Format("15:04")
			}
		}
		out = append(out, h)
	}
	return out
}
