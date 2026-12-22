package domain

import (
	"testing"
	"time"
)

func TestWorkedSubtractsOverlappingPausesOnce(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 3, 2, 22, m, 0, 0, time.UTC) }
	pauses := []Pause{{From: at(30), To: at(60)}, {From: at(10), To: at(40)}, {From: at(15), To: at(20)}, {From: at(200), To: at(210)}}
	if got := worked(at(0), at(120), pauses); got != 70*time.Minute {
		t.Fatalf("worked %v, want 70m", got)
	}
	if got := worked(at(20), at(30), pauses); got != 0 {
		t.Fatalf("inside a pause: %v, want 0", got)
	}
}

func TestNightShiftTargetsAddUp(t *testing.T) {
	plan := Plan{Name: "Night", Start: "22:00", End: "06:00", Breaks: []Break{{Start: "02:00", Minutes: 30, Name: "Meal"}}}
	day := time.Date(2026, 3, 2, 0, 0, 0, 0, time.Local)
	from, to := plan.window(day)
	sh := Shift{Start: from.UTC(), End: to.UTC(), Pauses: plan.pauses(day)}
	// Two jobs: 7 s pieces for three hours, then 11 s pieces after 20 minutes of changeover.
	jobs := []Job{{Start: sh.Start, Cycle: 7}, {Start: sh.Start.Add(3 * time.Hour), Cycle: 11, Setup: 20}}
	c := newCalc(sh, jobs, nil)
	want := int64(2906) // 10800/7 + 15000/11 = 2906.49
	if got := c.target(sh.End); got != want {
		t.Fatalf("target %d, want %d", got, want)
	}
	sum := int64(0)
	hours := c.hours(sh.End.Add(time.Minute), defaults())
	for _, h := range hours {
		sum += h.Target
	}
	if len(hours) != 8 || sum != want {
		t.Fatalf("%d hours add up to %d, want 8 and %d", len(hours), sum, want)
	}
}

func TestStatusStopsOnlyInWorkedTime(t *testing.T) {
	start := time.Date(2026, 3, 2, 6, 0, 0, 0, time.UTC)
	sh := Shift{Start: start, End: start.Add(8 * time.Hour), Pauses: []Pause{{From: start.Add(time.Hour), To: start.Add(90 * time.Minute)}}}
	counts := []Count{{Minute: start.Add(59 * time.Minute), LastAt: start.Add(59 * time.Minute), Good: 60, Source: FromMachine}}
	c := newCalc(sh, []Job{{Start: start, Cycle: 60}}, counts)
	for _, x := range []struct {
		min  int
		want string
	}{{61, SignalBreak}, {91, SignalGreen}, {93, SignalStopped}} {
		if got := c.status(start.Add(time.Duration(x.min)*time.Minute), defaults()).Signal; got != x.want {
			t.Errorf("minute %d: %s, want %s", x.min, got, x.want)
		}
	}
}

func TestPlansOverlapAcrossMidnight(t *testing.T) {
	night := Plan{Start: "22:00", End: "06:00", Days: "sun"}
	early := Plan{Start: "05:00", End: "13:00", Days: "mon"}
	late := Plan{Start: "06:00", End: "14:00", Days: "mon"}
	if !plansOverlap(night, early) || plansOverlap(night, late) {
		t.Fatal("wrong overlap between Sunday night and Monday morning")
	}
}
