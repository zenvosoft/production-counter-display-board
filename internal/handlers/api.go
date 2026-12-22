package handlers

import (
	"net/http"
	"time"

	"zenvosoft.com/production-counter-display-board/internal/domain"
	"zenvosoft.com/production-counter-display-board/internal/platform/auth"
	"zenvosoft.com/production-counter-display-board/internal/platform/fault"
	"zenvosoft.com/production-counter-display-board/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("GET /api/v1/lines", auth.Viewer, h.apiLines)
	app.API("GET /api/v1/lines/{code}", auth.Viewer, h.apiLine)
	app.API("GET /api/v1/lines/{code}/text", auth.Viewer, h.apiText)
	app.API("POST /api/v1/lines/{code}/pulse", auth.Operator, h.apiPulse)
	app.API("POST /api/v1/lines/{code}/total", auth.Operator, h.apiTotal)
}

type apiLine struct {
	Line      string   `json:"line"`
	Name      string   `json:"name,omitempty"`
	Area      string   `json:"area,omitempty"`
	Signal    string   `json:"signal"`
	Shift     string   `json:"shift,omitempty"`
	ShiftName string   `json:"shift_name,omitempty"`
	Product   string   `json:"product,omitempty"`
	Order     string   `json:"order,omitempty"`
	Target    int64    `json:"target"`
	Actual    int64    `json:"actual"`
	Scrap     int64    `json:"scrap"`
	Diff      int64    `json:"difference"`
	Percent   *float64 `json:"percent"` // null while the target is 0
	Planned   int64    `json:"planned_end_of_shift"`
	Forecast  int64    `json:"forecast_end_of_shift"`
	LastPiece string   `json:"last_piece,omitempty"`
	Message   string   `json:"message,omitempty"`
}

func toAPI(r domain.BoardRow) apiLine {
	s := r.Status
	out := apiLine{Line: r.Line.Code, Name: r.Line.Name, Area: r.Line.Area, Signal: s.Signal, Target: s.Target, Actual: s.Good, Scrap: s.Scrap,
		Diff: s.Diff, Planned: s.Planned, Forecast: s.Forecast, Message: r.Message}
	if r.HasShift {
		out.Shift, out.ShiftName = r.Shift.Number(), r.Shift.Name
	}
	if s.HasJob {
		out.Product, out.Order = s.Job.Code, s.Job.Order
	}
	if s.HasPct {
		p := float64(int64(s.Pct*10+0.5)) / 10
		out.Percent = &p
	}
	if !s.LastAt.IsZero() {
		out.LastPiece = s.LastAt.UTC().Format(time.RFC3339)
	}
	return out
}

func (h *handler) apiLines(c *web.Ctx) error {
	b, err := h.svc.Board(c.Query("area"))
	if err != nil {
		return err
	}
	out := make([]apiLine, 0, len(b.Rows))
	for _, r := range b.Rows {
		out = append(out, toAPI(r))
	}
	return c.JSON(http.StatusOK, map[string]any{"at": b.At.UTC().Format(time.RFC3339), "lines": out})
}

func (h *handler) apiLine(c *web.Ctx) error {
	r, err := h.svc.DisplayByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toAPI(r))
}

// apiText is for text displays and small controllers that cannot read JSON.
func (h *handler) apiText(c *web.Ctx) error {
	r, err := h.svc.DisplayByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.Header().Set("Cache-Control", "no-store")
	_, err = c.W.Write([]byte(r.TextLine() + "\r\n"))
	return err
}

func readTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return t, fault.Invalid("at", "Write the time as 2026-01-31T14:05:00Z.")
	}
	return t, nil
}

func (h *handler) apiPulse(c *web.Ctx) error {
	in := struct {
		Good  int64  `json:"good"`
		Scrap int64  `json:"scrap"`
		At    string `json:"at"`
	}{}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	at, err := readTime(in.At)
	if err != nil {
		return err
	}
	r, err := h.svc.Pulse(c.Actor(), c.R.PathValue("code"), in.Good, in.Scrap, at)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toAPI(r))
}

func (h *handler) apiTotal(c *web.Ctx) error {
	in := struct {
		Total *int64 `json:"total"`
		At    string `json:"at"`
	}{}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if in.Total == nil {
		return fault.Invalid("total", "Send total, the value of the machine counter.")
	}
	at, err := readTime(in.At)
	if err != nil {
		return err
	}
	r, added, note, err := h.svc.Total(c.Actor(), c.R.PathValue("code"), *in.Total, at)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, struct {
		Added int64  `json:"added"`
		Note  string `json:"note,omitempty"`
		apiLine
	}{added, note, toAPI(r)})
}
