// Package domain holds the counting, target and shift rules of the display
// board. It knows nothing about HTTP.
package domain

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/platform/store"
)

// Settings are the plant-wide display rules.
type Settings struct {
	store.Meta
	Organisation string  `json:"organisation"`
	GreenPct     float64 `json:"green_pct"`    // at or above: on target
	YellowPct    float64 `json:"yellow_pct"`   // at or above: slightly behind; below: behind
	StopFactor   float64 `json:"stop_factor"`  // planned cycles without a piece before the line counts as stopped
	StopSeconds  int64   `json:"stop_seconds"` // but never earlier than this
	Explain      bool    `json:"explain"`      // sign-off needs a reason for every missed hour
}

func defaults() Settings {
	return Settings{GreenPct: 95, YellowPct: 85, StopFactor: 3, StopSeconds: 120, Explain: true}
}

// Line is one counted production line, cell or machine.
type Line struct {
	store.Meta
	Code     string `json:"code"`
	Name     string `json:"name"`
	Area     string `json:"area"`
	Active   bool   `json:"active"`
	PerPulse int64  `json:"per_pulse"` // pieces for one pulse, e.g. mould cavities
	Rollover int64  `json:"rollover"`  // value at which the machine counter returns to 0; 0 = it does not
	MaxJump  int64  `json:"max_jump"`  // largest believable step between two counter readings

	LastTotal   int64     `json:"last_total"`
	LastTotalAt time.Time `json:"last_total_at"`

	Message      string    `json:"message"`
	MessageKind  string    `json:"message_kind"`
	MessageUntil time.Time `json:"message_until"`
	MessageBy    string    `json:"message_by"`
}

// Label is the code and name.
func (l Line) Label() string { return label(l.Code, l.Name) }

// MessageAt returns the message if it is still valid.
func (l Line) MessageAt(now time.Time) string {
	if l.Message == "" || (!l.MessageUntil.IsZero() && !now.Before(l.MessageUntil)) {
		return ""
	}
	return l.Message
}

// Product is something a line makes, with the planned time for one piece.
type Product struct {
	store.Meta
	Code   string  `json:"code"`
	Name   string  `json:"name"`
	Cycle  float64 `json:"cycle"` // planned seconds for one good piece
	Active bool    `json:"active"`
}

// Label is the code and name.
func (p Product) Label() string { return label(p.Code, p.Name) }

// PerHour is the planned rate.
func (p Product) PerHour() float64 { return perHour(p.Cycle) }

func perHour(cycle float64) float64 {
	if cycle <= 0 {
		return 0
	}
	return 3600 / cycle
}

func label(code, name string) string {
	if name == "" {
		return code
	}
	return code + " " + name
}

// Break is a planned pause in a shift plan, in wall-clock time.
type Break struct {
	Start   string `json:"start"` // "09:00"
	Minutes int64  `json:"minutes"`
	Name    string `json:"name"`
}

// Plan is a repeating shift.
type Plan struct {
	store.Meta
	Name   string  `json:"name"`
	LineID int64   `json:"line_id"` // 0 = every line
	Start  string  `json:"start"`
	End    string  `json:"end"` // not later than Start: ends the next day
	Days   string  `json:"days"`
	Breaks []Break `json:"breaks"`
	Auto   bool    `json:"auto"` // open the shift by itself with the last job of the line
	Active bool    `json:"active"`
}

// DayKeys are the weekdays in the order shown on forms, Monday first.
var DayKeys = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// On tells whether the plan starts a shift on the weekday.
func (p Plan) On(d time.Weekday) bool {
	return strings.Contains(p.Days, DayKeys[(int(d)+6)%7])
}

// Hours is the readable time span.
func (p Plan) Hours() string { return p.Start + " to " + p.End }

// BreakText writes the breaks one per line, as they are typed.
func (p Plan) BreakText() string {
	out := make([]string, 0, len(p.Breaks))
	for _, b := range p.Breaks {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %d %s", b.Start, b.Minutes, b.Name)))
	}
	return strings.Join(out, "\n")
}

// window returns the start and end of the shift that begins on the given day.
func (p Plan) window(day time.Time) (time.Time, time.Time) {
	start := atClock(day, p.Start)
	end := atClock(day, p.End)
	if !end.After(start) {
		end = atClock(day.AddDate(0, 0, 1), p.End)
	}
	return start, end
}

// pauses places the breaks inside a shift that starts on the given day.
func (p Plan) pauses(day time.Time) []Pause {
	start, end := p.window(day)
	var out []Pause
	for _, b := range p.Breaks {
		at := atClock(day, b.Start)
		if at.Before(start) {
			at = atClock(day.AddDate(0, 0, 1), b.Start)
		}
		to := at.Add(time.Duration(b.Minutes) * time.Minute)
		if at.Before(end) {
			out = append(out, Pause{From: at.UTC(), To: earlier(to, end).UTC(), Name: b.Name})
		}
	}
	return out
}

// atClock uses the local wall clock, so a shift still starts at 06:00 on the
// days when the clocks change.
func atClock(day time.Time, clock string) time.Time {
	h, m, _ := parseClock(clock)
	day = day.Local()
	return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.Local)
}

func parseClock(s string) (h, m int, ok bool) {
	t, err := time.Parse("15:04", s)
	return t.Hour(), t.Minute(), err == nil && len(s) == 5
}

// ParseBreaks reads one break per line: "09:00 15 Coffee".
func ParseBreaks(text string) ([]Break, error) {
	var out []Break
	for i, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		b := Break{Start: f[0], Name: "Break"}
		_, _, ok := parseClock(f[0])
		if len(f) > 1 {
			b.Minutes, _ = strconv.ParseInt(f[1], 10, 64)
		}
		if !ok || b.Minutes < 1 || b.Minutes > 240 {
			return nil, fmt.Errorf("line %d must look like: 09:00 15 Coffee (start, minutes from 1 to 240, name)", i+1)
		}
		if len(f) > 2 {
			b.Name = strings.Join(f[2:], " ")
		}
		if len([]rune(b.Name)) > 40 {
			return nil, fmt.Errorf("line %d: the name is longer than 40 characters", i+1)
		}
		out = append(out, b)
	}
	return out, nil
}

// Pause is planned time without production. It lowers the target.
type Pause struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Name  string    `json:"name"`
	Extra bool      `json:"extra"` // added during the shift, not from the plan
	By    string    `json:"by"`
}

// Shift is one shift worked on one line.
type Shift struct {
	store.Meta
	LineID  int64     `json:"line_id"`
	PlanID  int64     `json:"plan_id"`
	Name    string    `json:"name"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Pauses  []Pause   `json:"pauses"`
	Crew    int64     `json:"crew"`
	Leader  string    `json:"leader"`
	Folded  bool      `json:"folded"` // minute counts were folded into hours at sign-off
	Closed  bool      `json:"closed"`
	SignBy  string    `json:"sign_by"`
	SignAt  time.Time `json:"sign_at"`
	SignOff string    `json:"sign_off"`
}

// Number is the readable shift number.
func (s Shift) Number() string { return fmt.Sprintf("SH-%06d", s.ID) }

// Running tells whether the shift covers the moment.
func (s Shift) Running(now time.Time) bool {
	return !s.Closed && !now.Before(s.Start) && now.Before(s.End)
}

// StateText names the state of the shift.
func (s Shift) StateText() string {
	switch now := time.Now(); {
	case s.Closed:
		return "Signed off"
	case s.Running(now):
		return "Running"
	case now.Before(s.Start):
		return "Not started"
	}
	return "Waiting for sign-off"
}

// Job is a product made during a shift. The planned cycle is copied, so later
// changes to the product do not rewrite old targets.
type Job struct {
	store.Meta
	ShiftID   int64     `json:"shift_id"`
	ProductID int64     `json:"product_id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Order     string    `json:"order"`
	Quantity  int64     `json:"quantity"` // good pieces wanted for the order; 0 = open
	Start     time.Time `json:"start"`
	Setup     int64     `json:"setup"` // planned changeover minutes at the start, without target
	Cycle     float64   `json:"cycle"`
}

// Label is the product with its order.
func (j Job) Label() string {
	if j.Order == "" {
		return j.Code
	}
	return j.Code + ", order " + j.Order
}

// Sources of a count.
const (
	FromMachine    = "machine"
	FromPerson     = "person"
	FromCorrection = "correction"
)

// Count is a number of pieces in one minute. Machine pulses in the same minute
// share one record. ShiftID 0 means that no shift covered the time.
type Count struct {
	store.Meta
	LineID  int64     `json:"line_id"`
	ShiftID int64     `json:"shift_id"`
	JobID   int64     `json:"job_id"`
	Minute  time.Time `json:"minute"`
	LastAt  time.Time `json:"last_at"`
	Good    int64     `json:"good"`
	Scrap   int64     `json:"scrap"`
	Source  string    `json:"source"`
	By      string    `json:"by"`
	Note    string    `json:"note"`
}

// Reason is a cause of lost pieces.
type Reason struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// Label is the code and name.
func (r Reason) Label() string { return label(r.Code, r.Name) }

// Loss explains pieces missed in one hour of a shift.
type Loss struct {
	store.Meta
	ShiftID  int64     `json:"shift_id"`
	Hour     time.Time `json:"hour"` // start of the hour row
	ReasonID int64     `json:"reason_id"`
	Pieces   int64     `json:"pieces"`
	Note     string    `json:"note"`
	Action   string    `json:"action"`
	By       string    `json:"by"`
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func sortPauses(p []Pause) {
	sort.SliceStable(p, func(i, j int) bool { return p[i].From.Before(p[j].From) })
}
