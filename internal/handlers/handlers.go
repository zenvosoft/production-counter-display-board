// Package handlers connects HTTP routes to the board service.
package handlers

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/domain"
	"zenvosoft.com/production-counter-display-board/internal/platform/auth"
	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/web"
)

type handler struct {
	svc    *domain.Service
	public bool // displays work without sign-in
}

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service, public bool) {
	h := &handler{svc: svc, public: public}

	app.Page("GET /dashboard", auth.Viewer, h.dashboard)
	app.Public("GET /display", h.displayAll)
	app.Public("GET /display/{id}", h.display)

	app.Page("GET /shifts", auth.Viewer, h.shiftList)
	app.Page("GET /shifts.csv", auth.Viewer, h.shiftCSV)
	app.Page("GET /shifts/new", auth.Operator, h.shiftNew)
	app.Page("POST /shifts/new", auth.Operator, h.shiftOpen)
	app.Page("GET /shifts/{id}", auth.Viewer, h.shiftShow)
	app.Page("GET /shifts/{id}/hours.csv", auth.Viewer, h.hourCSV)
	app.Page("GET /shifts/{id}/count", auth.Operator, h.countForm)
	app.Page("POST /shifts/{id}/count", auth.Operator, h.count)
	app.Page("GET /shifts/{id}/job", auth.Operator, h.jobNew)
	app.Page("POST /shifts/{id}/job", auth.Operator, h.jobChange)
	app.Page("POST /shifts/{id}/loss", auth.Operator, h.lossAdd)
	app.Page("POST /losses/{id}/delete", auth.Operator, h.lossDelete)
	app.Page("GET /jobs/{id}/edit", auth.Supervisor, h.jobEdit)
	app.Page("POST /jobs/{id}/edit", auth.Supervisor, h.jobSave)
	app.Page("GET /shifts/{id}/edit", auth.Supervisor, h.shiftEdit)
	app.Page("POST /shifts/{id}/edit", auth.Supervisor, h.shiftSave)
	app.Page("POST /shifts/{id}/pause", auth.Supervisor, h.pauseAdd)
	app.Page("POST /shifts/{id}/pause/remove", auth.Supervisor, h.pauseRemove)
	app.Page("POST /shifts/{id}/correct", auth.Supervisor, h.correct)
	app.Page("POST /shifts/{id}/signoff", auth.Supervisor, h.signOff)
	app.Page("POST /shifts/{id}/reopen", auth.Supervisor, h.reopen)
	app.Page("POST /shifts/{id}/delete", auth.Supervisor, h.shiftDelete)

	app.Page("GET /lines", auth.Viewer, h.lineList)
	app.Page("GET /lines/new", auth.Supervisor, h.lineNew)
	app.Page("POST /lines/new", auth.Supervisor, h.lineSave)
	app.Page("GET /lines/{id}", auth.Viewer, h.lineShow)
	app.Page("GET /lines/{id}/edit", auth.Supervisor, h.lineEdit)
	app.Page("POST /lines/{id}/edit", auth.Supervisor, h.lineSave)
	app.Page("POST /lines/{id}/message", auth.Operator, h.message)
	app.Page("POST /lines/{id}/counter", auth.Supervisor, h.counterReset)
	app.Page("POST /lines/{id}/discard", auth.Supervisor, h.discard)

	app.Page("GET /products", auth.Viewer, h.productList)
	app.Page("GET /products/new", auth.Supervisor, h.productNew)
	app.Page("POST /products/new", auth.Supervisor, h.productSave)
	app.Page("GET /products/{id}/edit", auth.Supervisor, h.productEdit)
	app.Page("POST /products/{id}/edit", auth.Supervisor, h.productSave)

	app.Page("GET /plans", auth.Supervisor, h.planList)
	app.Page("GET /plans/new", auth.Supervisor, h.planNew)
	app.Page("POST /plans/new", auth.Supervisor, h.planSave)
	app.Page("GET /plans/{id}/edit", auth.Supervisor, h.planEdit)
	app.Page("POST /plans/{id}/edit", auth.Supervisor, h.planSave)
	app.Page("POST /plans/open", auth.Supervisor, h.planOpen)

	app.Page("GET /reasons", auth.Supervisor, h.reasonList)
	app.Page("GET /reasons/new", auth.Supervisor, h.reasonNew)
	app.Page("POST /reasons/new", auth.Supervisor, h.reasonSave)
	app.Page("GET /reasons/{id}/edit", auth.Supervisor, h.reasonEdit)
	app.Page("POST /reasons/{id}/edit", auth.Supervisor, h.reasonSave)

	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /settings", auth.Supervisor, h.settingsForm)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	h.registerAPI(app)
}

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func shiftPath(id int64) string { return fmt.Sprintf("/shifts/%d", id) }
func linePath(id int64) string  { return fmt.Sprintf("/lines/%d", id) }

func (h *handler) dashboard(c *web.Ctx) error {
	b, err := h.svc.Board(c.Query("area"))
	if err != nil {
		return err
	}
	return c.Render("board", "Board", b)
}

// mayView lets the displays run without sign-in when the server allows it.
func (h *handler) mayView(c *web.Ctx) error {
	if h.public || c.User.Can(auth.Viewer) {
		return nil
	}
	return fault.Denied("Sign in to see this display, or start the server with PUBLIC_BOARD=true for screens without a user.")
}

func (h *handler) displayAll(c *web.Ctx) error {
	if err := h.mayView(c); err != nil {
		return err
	}
	b, err := h.svc.Board(c.Query("area"))
	if err != nil {
		return err
	}
	return c.Render("display_all", "Production display", b)
}

func (h *handler) display(c *web.Ctx) error {
	if err := h.mayView(c); err != nil {
		return err
	}
	id, err := c.PathID()
	if err != nil {
		return err
	}
	row, err := h.svc.Display(id)
	if err != nil {
		return err
	}
	return c.Render("display", row.Line.Code+" display", struct {
		At time.Time
		R  domain.BoardRow
	}{time.Now(), row})
}

type lineForm struct {
	F   *web.Form
	New bool
}

func (h *handler) lineList(c *web.Ctx) error {
	lines, err := h.svc.Lines(false)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, lines, 50)
	return c.Render("lines", "Lines", struct {
		Lines []domain.Line
		Pager web.Pager
	}{items, pager})
}

func (h *handler) lineShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.LineDetail(id)
	if err != nil {
		return err
	}
	return c.Render("line", v.Line.Label(), v)
}

func (h *handler) lineNew(c *web.Ctx) error {
	return c.Render("line_form", "Add line", lineForm{web.NewForm(map[string]string{"per_pulse": "1", "max_jump": "1000"}), true})
}

func (h *handler) lineEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.LineDetail(id)
	if err != nil {
		return err
	}
	l := v.Line
	return c.Render("line_form", "Edit line", lineForm{web.NewForm(map[string]string{
		"code": l.Code, "name": l.Name, "area": l.Area, "per_pulse": web.IDString(l.PerPulse), "rollover": web.IDString(l.Rollover),
		"max_jump": web.IDString(l.MaxJump), "active": web.Checked(l.Active),
	}), false})
}

func (h *handler) lineSave(c *web.Ctx) error {
	f := c.Form()
	isNew := c.R.PathValue("id") == ""
	l := domain.Line{
		Code:     f.Text("code", "Code", 20, true),
		Name:     f.Text("name", "Name", 60, false),
		Area:     f.Text("area", "Area", 40, false),
		PerPulse: f.Int("per_pulse", "Pieces per pulse", 1, 1000, true),
		Rollover: f.Int("rollover", "Counter range", 2, 1e15, false),
		MaxJump:  f.Int("max_jump", "Largest step", 1, 1e9, true),
		Active:   f.Bool("active"),
	}
	if strings.ContainsAny(l.Code, "/?#% ") {
		f.Fail("code", "Use a code without spaces and without / ? # %, because it is part of the API address.")
	}
	if !isNew {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		l.ID = id
	}
	if f.OK() {
		id, err := h.svc.SaveLine(c.Actor(), l)
		if err == nil {
			return c.Redirect(linePath(id), "ok", "Line saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("line_form", "Line", lineForm{f, isNew})
}

func (h *handler) message(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	text := f.Text("message", "Message", 120, false)
	kind := f.Choice("kind", "Kind", []web.Option{{Value: "info"}, {Value: "warn"}}, false)
	until := f.DateTime("until", "Show until", false)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.SetMessage(c.Actor(), id, text, kind, until); err != nil {
		return err
	}
	if text == "" {
		return c.Redirect(linePath(id), "ok", "Message cleared.")
	}
	return c.Redirect(linePath(id), "ok", "The display shows the message.")
}

func (h *handler) counterReset(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.ResetCounter(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect(linePath(id), "ok", "The next counter reading becomes the new start value.")
}

func (h *handler) discard(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.DiscardLoose(c.Actor(), id, reason); err != nil {
		return err
	}
	return c.Redirect(linePath(id), "ok", "Counts outside a shift were discarded.")
}

type reportData struct {
	F      *web.Form
	Lines  []web.Option
	R      domain.Report
	Days   []web.Point
	Losses []web.Point
	Export string
}

// reports covers the last 30 days unless dates are given. The end date is
// included.
func (h *handler) reports(c *web.Ctx) error {
	d := reportData{}
	r, f, err := h.report(c)
	if err != nil {
		return err
	}
	d.F, d.R = f, r
	if d.Lines, err = h.lineOptions(false); err != nil {
		return err
	}
	if !f.OK() {
		return c.RenderInvalid("reports", "Reports", d)
	}
	for _, g := range r.Days {
		d.Days = append(d.Days, web.Point{Label: g.Label, Value: g.Pct(), Text: fmt.Sprintf("%.1f%% (%d of %d)", g.Pct(), g.Good, g.Target)})
	}
	for _, g := range r.Losses {
		d.Losses = append(d.Losses, web.Point{Label: g.Label, Value: float64(g.Good), Text: fmt.Sprintf("%d in %d entries", g.Good, g.Shifts)})
	}
	d.Export = "/shifts.csv?" + url.Values{"from": {f.Get("from")}, "to": {f.Get("to")}, "line": {f.Get("line")}}.Encode()
	return c.Render("reports", "Reports", d)
}

func (h *handler) report(c *web.Ctx) (domain.Report, *web.Form, error) {
	now := time.Now()
	f := web.NewForm(map[string]string{"from": c.Query("from"), "to": c.Query("to"), "line": c.Query("line")})
	if f.Get("from") == "" {
		f.Values.Set("from", web.FormatDate(now.AddDate(0, 0, -29)))
	}
	if f.Get("to") == "" {
		f.Values.Set("to", web.FormatDate(now))
	}
	from, to, line := f.Date("from", "From", true), f.Date("to", "To", true), f.ID("line", "Line", false)
	if f.OK() && to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	if !f.OK() {
		return domain.Report{}, f, nil
	}
	r, err := h.svc.Report(from, to.AddDate(0, 0, 1), line)
	if err != nil && f.Absorb(err) {
		err = nil
	}
	return r, f, err
}

func (h *handler) lineOptions(activeOnly bool) ([]web.Option, error) {
	lines, err := h.svc.Lines(activeOnly)
	out := make([]web.Option, 0, len(lines))
	for _, l := range lines {
		out = append(out, web.Option{Value: web.IDString(l.ID), Label: l.Label()})
	}
	return out, err
}

func (h *handler) settingsForm(c *web.Ctx) error {
	v, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Display rules", web.NewForm(map[string]string{
		"organisation": v.Organisation, "green_pct": web.FormatFloat(v.GreenPct), "yellow_pct": web.FormatFloat(v.YellowPct),
		"stop_factor": web.FormatFloat(v.StopFactor), "stop_seconds": strconv.FormatInt(v.StopSeconds, 10), "explain": web.Checked(v.Explain),
	}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{
		Organisation: f.Text("organisation", "Organisation", 80, false),
		GreenPct:     f.Float("green_pct", "Green limit", 1, 200, true),
		YellowPct:    f.Float("yellow_pct", "Yellow limit", 0, 200, true),
		StopFactor:   f.Float("stop_factor", "Cycles without a piece", 1, 1000, true),
		StopSeconds:  f.Int("stop_seconds", "Shortest stop", 5, 86400, true),
		Explain:      f.Bool("explain"),
	}
	if f.OK() {
		err := h.svc.SaveSettings(c.Actor(), v)
		if err == nil {
			return c.Redirect("/settings", "ok", "Display rules saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Display rules", f)
}
