package handlers

import (
	"fmt"
	"net/url"
	"strconv"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/domain"
	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/web"
)

var stateOptions = []web.Option{{Value: "open", Label: "Not signed off"}, {Value: "closed", Label: "Signed off"}}

func (h *handler) shiftList(c *web.Ctx) error {
	q, state := c.Query("q"), c.Query("state")
	line, _ := strconv.ParseInt(c.Query("line"), 10, 64)
	rows, err := h.svc.Shifts(q, state, line)
	if err != nil {
		return err
	}
	lines, err := h.lineOptions(false)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 25)
	return c.Render("shifts", "Shifts", struct {
		Q, State, Line string
		States, Lines  []web.Option
		Rows           []domain.ShiftSum
		Pager          web.Pager
		Export         string
	}{q, state, c.Query("line"), stateOptions, lines, items, pager,
		"/shifts.csv?" + url.Values{"q": {q}, "state": {state}, "line": {c.Query("line")}}.Encode()})
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func pctText(has bool, v float64) string {
	if !has {
		return ""
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}

// shiftCSV exports the filtered list, or the period of a report.
func (h *handler) shiftCSV(c *web.Ctx) error {
	var rows []domain.ShiftSum
	if c.Query("from") != "" || c.Query("to") != "" {
		r, f, err := h.report(c)
		if err != nil {
			return err
		}
		if !f.OK() {
			return formFault(f)
		}
		rows = r.Shifts
	} else {
		line, _ := strconv.ParseInt(c.Query("line"), 10, 64)
		var err error
		if rows, err = h.svc.Shifts(c.Query("q"), c.Query("state"), line); err != nil {
			return err
		}
	}
	out := make([][]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, []string{r.Shift.Number(), r.Line.Code, r.Line.Name, r.Shift.Name, web.FormatDateTime(r.Shift.Start), web.FormatDateTime(r.Shift.End),
			r.Shift.Leader, itoa(r.Shift.Crew), r.Jobs, itoa(r.Target), itoa(r.Good), itoa(r.Scrap), itoa(r.Diff()), pctText(r.HasPct, r.Pct), r.Shift.StateText(), r.Shift.SignBy})
	}
	return c.CSV("shifts.csv", []string{"Shift", "Line", "Line name", "Shift name", "Start", "End", "Leader", "People", "Jobs", "Target", "Good", "Scrap",
		"Difference", "Percent of target", "State", "Signed off by"}, out)
}

type shiftForm struct {
	F        *web.Form
	Lines    []web.Option
	Plans    []web.Option
	Products []web.Option
}

func (h *handler) productOptions() ([]web.Option, error) {
	list, err := h.svc.Products("", true)
	out := make([]web.Option, 0, len(list))
	for _, p := range list {
		out = append(out, web.Option{Value: web.IDString(p.ID), Label: fmt.Sprintf("%s (%s an hour)", p.Label(), web.FormatFloat(float64(int(p.PerHour()*10+0.5))/10))})
	}
	return out, err
}

func (h *handler) shiftForm(f *web.Form) (d shiftForm, err error) {
	d.F = f
	if d.Lines, err = h.lineOptions(true); err != nil {
		return d, err
	}
	if d.Products, err = h.productOptions(); err != nil {
		return d, err
	}
	plans, err := h.svc.Plans(true)
	for _, p := range plans {
		d.Plans = append(d.Plans, web.Option{Value: web.IDString(p.Plan.ID), Label: fmt.Sprintf("%s, %s (%s)", p.Plan.Name, p.Plan.Hours(), p.Line)})
	}
	return d, err
}

func (h *handler) shiftNew(c *web.Ctx) error {
	d, err := h.shiftForm(web.NewForm(map[string]string{"line_id": c.Query("line"), "day": web.FormatDate(time.Now()), "setup": "0"}))
	if err != nil {
		return err
	}
	return c.Render("shift_new", "Open a shift", d)
}

func jobInput(f *web.Form) domain.JobInput {
	return domain.JobInput{
		ProductID: f.ID("product_id", "Product", true),
		Order:     f.Text("order", "Order", 40, false),
		Quantity:  f.Int("quantity", "Order quantity", 1, 1e9, false),
		Setup:     f.Int("setup", "Planned changeover", 0, 480, false),
	}
}

func (h *handler) shiftOpen(c *web.Ctx) error {
	f := c.Form()
	in := domain.ShiftInput{
		LineID: f.ID("line_id", "Line", true),
		PlanID: f.ID("plan_id", "Shift plan", false),
		Day:    f.Date("day", "Day", false),
		Name:   f.Text("name", "Name", 40, false),
		Start:  f.DateTime("start", "Start", false),
		End:    f.DateTime("end", "End", false),
		Crew:   f.Int("crew", "People", 0, 1000, false),
		Leader: f.Text("leader", "Leader", 60, false),
		Job:    jobInput(f),
	}
	if f.OK() {
		id, err := h.svc.OpenShift(c.Actor(), in)
		if err == nil {
			return c.Redirect(shiftPath(id), "ok", "Shift opened. The display follows the target from its start.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.shiftForm(f)
	if err != nil {
		return err
	}
	return c.RenderInvalid("shift_new", "Open a shift", d)
}

func (h *handler) shift(c *web.Ctx) (domain.ShiftView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.ShiftView{}, err
	}
	return h.svc.ShiftDetail(id)
}

func hourValue(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func (h *handler) shiftShow(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	reasons, err := h.svc.Reasons(true)
	if err != nil {
		return err
	}
	d := struct {
		domain.ShiftView
		F       *web.Form
		Hours2  []web.Option
		Reasons []web.Option
	}{ShiftView: v, F: web.NewForm(nil)}
	for _, x := range v.Hours {
		if x.State != "future" && x.Open() > 0 {
			d.Hours2 = append(d.Hours2, web.Option{Value: hourValue(x.From), Label: fmt.Sprintf("%s (%d missing)", x.From.Local().Format("15:04"), x.Open())})
		}
	}
	for _, r := range reasons {
		d.Reasons = append(d.Reasons, web.Option{Value: web.IDString(r.ID), Label: r.Label()})
	}
	return c.Render("shift", v.Shift.Number(), d)
}

func (h *handler) hourCSV(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	var rows [][]string
	for _, x := range v.Hours {
		if x.State == "future" {
			continue
		}
		why := ""
		for i, l := range x.Losses {
			if i > 0 {
				why += "; "
			}
			why += fmt.Sprintf("%d %s", l.Loss.Pieces, l.Reason.Label())
			if l.Loss.Note != "" {
				why += " (" + l.Loss.Note + ")"
			}
		}
		rows = append(rows, []string{web.FormatDateTime(x.From), web.FormatDateTime(x.To), itoa(x.Target), itoa(x.Good), itoa(x.Scrap), itoa(x.CumTarget), itoa(x.CumGood),
			itoa(x.CumDiff()), pctText(x.HasPct, x.Pct), itoa(x.Missing), itoa(x.Open()), why, x.Pauses})
	}
	return c.CSV(v.Shift.Number()+"-hours.csv", []string{"From", "To", "Target", "Good", "Scrap", "Target so far", "Good so far", "Difference so far", "Percent",
		"Missing", "Without reason", "Reasons", "Planned pauses"}, rows)
}

func (h *handler) countForm(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	return c.Render("count", "Count pieces", struct {
		domain.ShiftView
		Pads []int
	}{v, []int{1, 5, 10}})
}

func (h *handler) count(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	good, scrap := f.Int("good", "Good", 0, 1e6, false), f.Int("scrap", "Scrap", 0, 1e6, false)
	at, note := f.DateTime("at", "Time", false), f.Text("note", "Note", 200, false)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.CountByHand(c.Actor(), id, good, scrap, at, note); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id)+"/count", "ok", fmt.Sprintf("Counted: %d good, %d scrap.", good, scrap))
}

func (h *handler) correct(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	good, scrap := f.Int("good", "Good", -1e6, 1e6, false), f.Int("scrap", "Scrap", -1e6, 1e6, false)
	at, reason := f.DateTime("at", "Time", true), f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.Correct(c.Actor(), id, good, scrap, at, reason); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id), "ok", "Count corrected.")
}

type jobForm struct {
	F        *web.Form
	Shift    domain.Shift
	Job      domain.Job
	Products []web.Option
}

func (h *handler) jobNew(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	products, err := h.productOptions()
	if err != nil {
		return err
	}
	return c.Render("job_new", "Change product", jobForm{F: web.NewForm(map[string]string{"setup": "0"}), Shift: v.Shift, Products: products})
}

func (h *handler) jobChange(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	f := c.Form()
	in := jobInput(f)
	in.Start = f.DateTime("start", "Start", false)
	if f.OK() {
		err := h.svc.ChangeJob(c.Actor(), v.Shift.ID, in)
		if err == nil {
			return c.Redirect(shiftPath(v.Shift.ID), "ok", "The target now follows the new product.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	products, err := h.productOptions()
	if err != nil {
		return err
	}
	return c.RenderInvalid("job_new", "Change product", jobForm{F: f, Shift: v.Shift, Products: products})
}

func (h *handler) jobEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	j, sh, err := h.svc.Job(id)
	if err != nil {
		return err
	}
	return c.Render("job_edit", "Correct job", jobForm{Job: j, Shift: sh, F: web.NewForm(map[string]string{
		"order": j.Order, "quantity": web.IDString(j.Quantity), "setup": itoa(j.Setup), "cycle": web.FormatFloat(j.Cycle),
	})})
}

func (h *handler) jobSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	j, sh, err := h.svc.Job(id)
	if err != nil {
		return err
	}
	f := c.Form()
	order := f.Text("order", "Order", 40, false)
	quantity := f.Int("quantity", "Order quantity", 1, 1e9, false)
	setup := f.Int("setup", "Planned changeover", 0, 480, false)
	cycle := f.Float("cycle", "Seconds for one piece", 0.01, 86400, true)
	if f.OK() {
		_, err := h.svc.EditJob(c.Actor(), id, order, quantity, setup, cycle)
		if err == nil {
			return c.Redirect(shiftPath(sh.ID), "ok", "Job corrected.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("job_edit", "Correct job", jobForm{Job: j, Shift: sh, F: f})
}

func (h *handler) shiftEdit(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	s := v.Shift
	return c.Render("shift_edit", "Change shift", jobForm{Shift: s, F: web.NewForm(map[string]string{
		"name": s.Name, "leader": s.Leader, "crew": itoa(s.Crew), "end": web.FormatDateTime(s.End),
	})})
}

func (h *handler) shiftSave(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	f := c.Form()
	name, leader := f.Text("name", "Name", 40, true), f.Text("leader", "Leader", 60, false)
	crew, end := f.Int("crew", "People", 0, 1000, false), f.DateTime("end", "End", true)
	if f.OK() {
		err := h.svc.EditShift(c.Actor(), v.Shift.ID, name, leader, crew, end)
		if err == nil {
			return c.Redirect(shiftPath(v.Shift.ID), "ok", "Shift changed.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("shift_edit", "Change shift", jobForm{Shift: v.Shift, F: f})
}

func (h *handler) pauseAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	from, minutes := f.DateTime("from", "Start", true), f.Int("minutes", "Minutes", 1, 480, true)
	name := f.Text("name", "Name", 40, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.AddPause(c.Actor(), id, from, minutes, name); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id), "ok", "Planned pause added. The target is lower now.")
}

func (h *handler) pauseRemove(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	n := f.Int("index", "Pause", 0, 1000, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.RemovePause(c.Actor(), id, n); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id), "ok", "Planned pause removed.")
}

func (h *handler) lossAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	hour := f.Int("hour", "Hour", 1, 1<<40, true)
	l := domain.Loss{
		ShiftID:  id,
		Hour:     time.Unix(hour, 0),
		ReasonID: f.ID("reason_id", "Reason", true),
		Pieces:   f.Int("pieces", "Pieces", 1, 1e9, true),
		Note:     f.Text("note", "What happened", 200, false),
		Action:   f.Text("action", "Action", 200, false),
	}
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.AddLoss(c.Actor(), l); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id), "ok", "Reason recorded.")
}

func (h *handler) lossDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	shift, err := h.svc.DeleteLoss(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(shiftPath(shift), "ok", "Reason removed.")
}

func (h *handler) signOff(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	note := f.Text("note", "Note", 500, false)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.SignOff(c.Actor(), id, note); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id), "ok", "Shift signed off.")
}

func (h *handler) reopen(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.Reopen(c.Actor(), id, reason); err != nil {
		return err
	}
	return c.Redirect(shiftPath(id), "ok", "Shift reopened.")
}

func (h *handler) shiftDelete(c *web.Ctx) error {
	v, err := h.shift(c)
	if err != nil {
		return err
	}
	if c.Form().Get("confirm") != v.Shift.Number() {
		return fault.Invalid("", "Type %s to delete this shift.", v.Shift.Number())
	}
	if err := h.svc.DeleteShift(c.Actor(), v.Shift.ID); err != nil {
		return err
	}
	return c.Redirect(linePath(v.Line.ID), "ok", "Shift deleted. Its counts are kept on the line.")
}
