package handlers

import (
	"fmt"
	"strings"

	"zenvosoft.com/production-counter-display-board/internal/domain"
	"zenvosoft.com/production-counter-display-board/internal/platform/web"
)

type editForm struct {
	F   *web.Form
	New bool
}

// pathID reads the record of an edit page; a "new" page has none.
func pathID(c *web.Ctx) (int64, error) {
	if c.R.PathValue("id") == "" {
		return 0, nil
	}
	return c.PathID()
}

func (h *handler) productList(c *web.Ctx) error {
	list, err := h.svc.Products(c.Query("q"), false)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, list, 50)
	return c.Render("products", "Products and rates", struct {
		Q        string
		Products []domain.Product
		Pager    web.Pager
	}{c.Query("q"), items, pager})
}

func (h *handler) productNew(c *web.Ctx) error {
	return c.Render("product_form", "Add product", editForm{web.NewForm(nil), true})
}

func (h *handler) productEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	p, err := h.svc.Product(id)
	if err != nil {
		return err
	}
	return c.Render("product_form", "Edit product", editForm{web.NewForm(map[string]string{
		"code": p.Code, "name": p.Name, "cycle": web.FormatFloat(p.Cycle), "active": web.Checked(p.Active),
	}), false})
}

func (h *handler) productSave(c *web.Ctx) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	p := domain.Product{
		Code:   f.Text("code", "Code", 30, true),
		Name:   f.Text("name", "Name", 80, false),
		Active: f.Bool("active"),
	}
	p.ID = id
	p.Cycle = f.Float("cycle", "Seconds for one piece", 0.01, 86400, false)
	rate := f.Float("rate", "Pieces an hour", 0.05, 360000, false)
	switch {
	case p.Cycle > 0 && rate > 0:
		f.Fail("rate", "Enter either the seconds for one piece or the pieces an hour, not both.")
	case rate > 0:
		p.Cycle = 3600 / rate
	case p.Cycle == 0 && f.OK():
		f.Fail("cycle", "Enter the seconds for one piece or the pieces an hour.")
	}
	if f.OK() {
		err := h.svc.SaveProduct(c.Actor(), p)
		if err == nil {
			return c.Redirect("/products", "ok", "Product saved. Open shifts keep the rate they were started with.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("product_form", "Product", editForm{f, id == 0})
}

type dayBox struct {
	Key, Label string
	On         bool
}

type planForm struct {
	F     *web.Form
	New   bool
	Lines []web.Option
	Days  []dayBox
}

var dayNames = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

func (h *handler) planPage(c *web.Ctx, f *web.Form, isNew, invalid bool) error {
	lines, err := h.lineOptions(true)
	if err != nil {
		return err
	}
	d := planForm{F: f, New: isNew, Lines: lines}
	for i, k := range domain.DayKeys {
		d.Days = append(d.Days, dayBox{k, dayNames[i], f.Bool(k)})
	}
	if invalid {
		return c.RenderInvalid("plan_form", "Shift plan", d)
	}
	return c.Render("plan_form", "Shift plan", d)
}

func (h *handler) planList(c *web.Ctx) error {
	list, err := h.svc.Plans(false)
	if err != nil {
		return err
	}
	return c.Render("plans", "Shift plans", list)
}

func (h *handler) planNew(c *web.Ctx) error {
	f := web.NewForm(map[string]string{"start": "06:00", "end": "14:00"})
	for _, k := range domain.DayKeys[:5] {
		f.Values.Set(k, "on")
	}
	return h.planPage(c, f, true, false)
}

func (h *handler) planEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	p, err := h.svc.Plan(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{
		"name": p.Name, "line_id": web.IDString(p.LineID), "start": p.Start, "end": p.End, "breaks": p.BreakText(),
		"auto": web.Checked(p.Auto), "active": web.Checked(p.Active),
	})
	for _, k := range strings.Fields(p.Days) {
		f.Values.Set(k, "on")
	}
	return h.planPage(c, f, false, false)
}

func (h *handler) planSave(c *web.Ctx) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	p := domain.Plan{
		Name:   f.Text("name", "Name", 40, true),
		LineID: f.ID("line_id", "Line", false),
		Start:  f.Text("start", "Start", 5, true),
		End:    f.Text("end", "End", 5, true),
		Auto:   f.Bool("auto"),
		Active: f.Bool("active"),
	}
	p.ID = id
	var days []string
	for _, k := range domain.DayKeys {
		if f.Bool(k) {
			days = append(days, k)
		}
	}
	p.Days = strings.Join(days, " ")
	if p.Breaks, err = domain.ParseBreaks(f.Text("breaks", "Breaks", 1000, false)); err != nil {
		f.Fail("breaks", "Breaks: "+err.Error()+".")
	}
	if f.OK() {
		err := h.svc.SavePlan(c.Actor(), p)
		if err == nil {
			return c.Redirect("/plans", "ok", "Shift plan saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.planPage(c, f, id == 0, true)
}

func (h *handler) planOpen(c *web.Ctx) error {
	n, err := h.svc.OpenDue(c.Actor())
	if err != nil {
		return err
	}
	if n == 0 {
		return c.Redirect("/plans", "ok", "Nothing to open: no automatic plan is due, or the line has no earlier job to continue.")
	}
	return c.Redirect("/dashboard", "ok", fmt.Sprintf("%d planned shifts opened.", n))
}

func (h *handler) reasonList(c *web.Ctx) error {
	list, err := h.svc.Reasons(false)
	if err != nil {
		return err
	}
	return c.Render("reasons", "Loss reasons", list)
}

func (h *handler) reasonNew(c *web.Ctx) error {
	return c.Render("reason_form", "Add reason", editForm{web.NewForm(nil), true})
}

func (h *handler) reasonEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	r, err := h.svc.Reason(id)
	if err != nil {
		return err
	}
	return c.Render("reason_form", "Edit reason", editForm{web.NewForm(map[string]string{"code": r.Code, "name": r.Name, "active": web.Checked(r.Active)}), false})
}

func (h *handler) reasonSave(c *web.Ctx) error {
	id, err := pathID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	r := domain.Reason{Code: f.Text("code", "Code", 20, true), Name: f.Text("name", "Name", 80, true), Active: f.Bool("active")}
	r.ID = id
	if f.OK() {
		err := h.svc.SaveReason(c.Actor(), r)
		if err == nil {
			return c.Redirect("/reasons", "ok", "Reason saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("reason_form", "Reason", editForm{f, id == 0})
}
