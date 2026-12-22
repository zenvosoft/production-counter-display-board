// Command production-counter-display-board shows target against actual for
// every production line on screens on the shop floor.
package main

import (
	"context"
	"log"
	"os"

	"zenvosoft.com/production-counter-display-board/internal/domain"
	"zenvosoft.com/production-counter-display-board/internal/handlers"
	"zenvosoft.com/production-counter-display-board/internal/platform/auth"
	"zenvosoft.com/production-counter-display-board/internal/platform/web"
	"zenvosoft.com/production-counter-display-board/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Production Counter Display Board",
		Tagline: "Show target against actual on the floor",
		Accent:  "#0f5f8a",
		Port:    8049,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Line operator",
			auth.Supervisor: "Shift leader",
		},
		Nav: []web.NavItem{
			{Label: "Board", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Shifts", Path: "/shifts", Role: auth.Viewer},
			{Label: "Lines", Path: "/lines", Role: auth.Viewer},
			{Label: "Products and rates", Path: "/products", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Shift plans", Path: "/plans", Role: auth.Supervisor},
			{Label: "Loss reasons", Path: "/reasons", Role: auth.Supervisor},
			{Label: "Display rules", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc, os.Getenv("PUBLIC_BOARD") == "true")
	app.OnStart(func(ctx context.Context) error {
		go svc.Schedule(ctx, app.Log)
		return nil
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
