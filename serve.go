package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"strconv"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/dstathis/openswiss/internal/api"
	"github.com/dstathis/openswiss/internal/email"
	"github.com/dstathis/openswiss/internal/handlers"
	"github.com/dstathis/openswiss/internal/markdown"
	"github.com/dstathis/openswiss/internal/metrics"
	mw "github.com/dstathis/openswiss/internal/middleware"
)

func runServe(_ []string) {
	dsn := mustEnv("DATABASE_URL")
	listen := getenv("LISTEN_ADDR", ":8080")
	secureCookies := getenv("SECURE_COOKIES", "true") != "false"
	baseURL := getenv("BASE_URL", "http://localhost:8080")
	rateLimit, _ := strconv.Atoi(getenv("RATE_LIMIT_PER_MIN", "60"))
	if rateLimit <= 0 {
		rateLimit = 60
	}
	authRateLimit, _ := strconv.Atoi(getenv("AUTH_RATE_LIMIT_PER_MIN", "10"))
	if authRateLimit <= 0 {
		authRateLimit = 10
	}
	trustedProxies, err := mw.ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	if err != nil {
		fatal("invalid TRUSTED_PROXIES", "err", err)
	}

	database, err := openDB(dsn)
	if err != nil {
		fatal("connect db", "err", err)
	}
	defer database.Close()

	tmpl, err := loadTemplates(templateFS)
	if err != nil {
		fatal("templates", "err", err)
	}
	renderer := &namedTemplate{root: tmpl}

	emailSender := &email.Sender{Config: email.Config{
		Host:     os.Getenv("SMTP_HOST"),
		Port:     getenv("SMTP_PORT", "587"),
		User:     os.Getenv("SMTP_USER"),
		Password: os.Getenv("SMTP_PASSWORD"),
		From:     os.Getenv("SMTP_FROM"),
	}}

	r, err := buildRouter(database, renderer, emailSender, serverConfig{
		secureCookies:  secureCookies,
		baseURL:        baseURL,
		rateLimit:      rateLimit,
		authRateLimit:  authRateLimit,
		trustedProxies: trustedProxies,
	})
	if err != nil {
		fatal("build router", "err", err)
	}

	srv := &http.Server{
		Addr:              listen,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		slog.Info("openswiss listening", "addr", listen)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
		close(serverErr)
	}()

	// Wait for SIGINT/SIGTERM or a fatal server error.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-serverErr:
		fatal("listen", "err", err)
	case sig := <-stop:
		slog.Info("received signal, shutting down", "signal", sig.String())
	}

	// Give in-flight requests up to 30s to finish before forcing the close.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "err", err)
	}
}

// serverConfig is the subset of runServe's environment that the router needs.
type serverConfig struct {
	secureCookies  bool
	baseURL        string
	rateLimit      int
	authRateLimit  int
	trustedProxies []*net.IPNet
}

// buildRouter wires every handler, middleware and route onto a chi router.
//
// Split out of runServe so the wiring is testable: a route that is never
// registered, or one left outside its auth group, is otherwise invisible until
// someone hits it in production. Middleware order is load-bearing and is
// commented inline.
func buildRouter(database *sql.DB, renderer handlers.TemplateRenderer, emailSender *email.Sender, cfg serverConfig) (http.Handler, error) {
	tournamentH := &handlers.TournamentHandler{DB: database, Tmpl: renderer}
	authH := &handlers.AuthHandler{DB: database, Tmpl: renderer, Email: emailSender, BaseURL: cfg.baseURL, SecureCookies: cfg.secureCookies}
	playerH := &handlers.PlayerHandler{DB: database, Tmpl: renderer}
	statsH := &handlers.StatsHandler{DB: database, Tmpl: renderer}
	adminH := &handlers.AdminHandler{DB: database, Tmpl: renderer}
	staffH := &handlers.StaffHandler{DB: database, Tmpl: renderer, Email: emailSender, BaseURL: cfg.baseURL}
	accountH := &handlers.AccountHandler{DB: database, Tmpl: renderer, Email: emailSender, BaseURL: cfg.baseURL}

	tournamentAPI := &api.TournamentAPI{DB: database}
	playersAPI := &api.PlayersAPI{DB: database}
	roundsAPI := &api.RoundsAPI{DB: database}
	roundTimerAPI := &api.RoundTimerAPI{DB: database}
	playoffAPI := &api.PlayoffAPI{DB: database}
	usersAPI := &api.UsersAPI{DB: database}
	statsAPI := &api.StatsAPI{DB: database}
	adminAPI := &api.AdminAPI{DB: database}
	staffAPI := &api.StaffAPI{DB: database, Email: emailSender, BaseURL: cfg.baseURL}

	collector := metrics.New()

	r := chi.NewRouter()
	// RequestID is outermost so the request ID is in context for any log line
	// emitted by Recover or anything downstream.
	r.Use(mw.RequestID)
	// Recover catches panics in any later middleware or handler so a single
	// bad request doesn't kill the process.
	r.Use(mw.Recover)
	// RealIP must come before any middleware that keys on the client IP
	// (rate limiter, future audit logging) so they all see the same value.
	r.Use(mw.RealIP(cfg.trustedProxies))
	r.Use(mw.SecureHeaders(cfg.secureCookies))
	r.Use(collector.Wrap)
	r.Use(mw.MaxBodySize(2 << 20))
	r.Use(mw.SessionAuth(database))
	r.Use(mw.APIKeyAuth(database))

	staticSub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("static fs: %w", err)
	}
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	r.Get("/metrics", collector.Handler())

	// Liveness: process is up. Used by container orchestrators to decide
	// whether to restart the pod.
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	// Readiness: process is up AND the database is reachable. Used to gate
	// load-balancer traffic. Pings with a short context so a flaky DB doesn't
	// hang the probe.
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := database.PingContext(ctx); err != nil {
			http.Error(w, "db unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Public web routes (CSRF-protected for state-changing requests).
	r.Group(func(r chi.Router) {
		r.Use(mw.CSRFProtect(cfg.secureCookies))

		r.Get("/", tournamentH.Home)
		r.Get("/tournaments", tournamentH.List)
		r.Get("/tournaments/{id}", tournamentH.Detail)

		// Player statistics are public: they re-index tournament results,
		// pairings and standings, all of which are already served
		// unauthenticated. Decklists are not included.
		r.Get("/players/{name}", statsH.PlayerStats)

		// Auth endpoints get an aggressive per-IP rate limit on top of the
		// per-account lockout enforced inside the Login handler. Together
		// they bound credential-stuffing throughput from any single source.
		r.Group(func(r chi.Router) {
			r.Use(mw.RateLimit(cfg.authRateLimit))

			r.Get("/login", authH.LoginPage)
			r.Post("/login", authH.Login)
			r.Get("/register", authH.RegisterPage)
			r.Post("/register", authH.Register)
			r.Post("/logout", authH.Logout)
			r.Get("/forgot-password", authH.ForgotPasswordPage)
			r.Post("/forgot-password", authH.ForgotPassword)
			r.Get("/reset-password", authH.ResetPasswordPage)
			r.Post("/reset-password", authH.ResetPassword)
			r.Get("/verify-email", authH.VerifyEmail)
			r.Post("/resend-verification", authH.ResendVerification)
		})

		r.Group(func(r chi.Router) {
			r.Use(mw.RequireAuth)

			r.Get("/dashboard", playerH.Dashboard)
			r.Get("/stats", statsH.MyStats)

			r.Get("/account", accountH.Page)
			r.Post("/account/display-name", accountH.UpdateDisplayName)
			r.Post("/account/api-keys", accountH.CreateAPIKey)
			r.Post("/account/api-keys/{id}/delete", accountH.DeleteAPIKey)

			// Routes that verify the current password get the same per-IP
			// limit as the login form — a live session shouldn't buy an
			// attacker an unmetered password oracle.
			r.Group(func(r chi.Router) {
				r.Use(mw.RateLimit(cfg.authRateLimit))

				r.Post("/account/password", accountH.ChangePassword)
				r.Post("/account/email", accountH.ChangeEmail)
			})

			r.Post("/tournaments/{id}/register", tournamentH.Register)
			r.Post("/tournaments/{id}/unregister", tournamentH.Unregister)
			r.Post("/tournaments/{id}/drop", tournamentH.RequestDrop)
			r.Get("/tournaments/{id}/decklist", tournamentH.DecklistPage)
			r.Post("/tournaments/{id}/decklist", tournamentH.SubmitDecklist)
		})

		// Markdown preview for the description editor. Auth-only, not
		// organizer-only: co-organizers reach the edit form through the
		// per-tournament staff tier without holding the global role.
		// Rate-limited because descriptions have no length cap, so each
		// request is unbounded parse work.
		r.Group(func(r chi.Router) {
			r.Use(mw.RequireAuth)
			r.Use(mw.RateLimit(cfg.rateLimit))

			r.Post("/tournaments/preview-description", tournamentH.PreviewDescription)
		})

		// Creation requires the global 'organizer' role; per-tournament
		// management routes only require auth and let the per-tournament
		// staff tier (admin / co_organizer / judge) decide access.
		r.Group(func(r chi.Router) {
			r.Use(mw.RequireAuth)
			r.Use(mw.RequireRole("organizer"))

			r.Get("/tournaments/new", tournamentH.NewPage)
			r.Post("/tournaments/new", tournamentH.Create)
		})

		r.Group(func(r chi.Router) {
			r.Use(mw.RequireAuth)

			r.Get("/tournaments/{id}/manage", tournamentH.ManagePage)
			r.Post("/tournaments/{id}/edit", tournamentH.EditTournament)
			r.Post("/tournaments/{id}/open-registration", tournamentH.OpenRegistration)
			r.Post("/tournaments/{id}/delete", tournamentH.Delete)
			r.Post("/tournaments/{id}/start", tournamentH.Start)
			r.Post("/tournaments/{id}/results", tournamentH.SubmitResults)
			r.Get("/tournaments/{id}/rounds/{round}/edit", tournamentH.EditRoundPage)
			r.Post("/tournaments/{id}/rounds/{round}/edit", tournamentH.AmendRound)
			r.Post("/tournaments/{id}/next-round", tournamentH.NextRound)
			r.Post("/tournaments/{id}/round-timer/start", tournamentH.StartRoundTimer)
			r.Post("/tournaments/{id}/round-timer/pause", tournamentH.PauseRoundTimer)
			r.Post("/tournaments/{id}/round-timer/resume", tournamentH.ResumeRoundTimer)
			r.Post("/tournaments/{id}/round-timer/clear", tournamentH.ClearRoundTimer)
			r.Post("/tournaments/{id}/re-pair", tournamentH.RepairRound)
			r.Post("/tournaments/{id}/finish", tournamentH.Finish)
			r.Post("/tournaments/{id}/add-player", tournamentH.AddPlayer)
			r.Post("/tournaments/{id}/drop-player", tournamentH.DropPlayer)
			r.Post("/tournaments/{id}/start-playoff", tournamentH.StartPlayoff)
			r.Post("/tournaments/{id}/playoff-results", tournamentH.PlayoffResults)
			r.Post("/tournaments/{id}/next-playoff-round", tournamentH.NextPlayoffRound)
			r.Get("/tournaments/{id}/registrations/{regID}/decklist", tournamentH.OrganizerDecklistPage)
			r.Post("/tournaments/{id}/registrations/{regID}/decklist", tournamentH.OrganizerSubmitDecklist)

			r.Get("/tournaments/{id}/staff", staffH.StaffPage)
			r.Post("/tournaments/{id}/staff", staffH.GrantStaff)
			r.Post("/tournaments/{id}/staff/{userID}/tier", staffH.UpdateStaffTier)
			r.Post("/tournaments/{id}/staff/{userID}/remove", staffH.RemoveStaff)
		})

		r.Group(func(r chi.Router) {
			r.Use(mw.RequireAuth)
			r.Use(mw.RequireRole("admin"))

			r.Get("/admin/users", adminH.UsersPage)
			r.Post("/admin/users/{id}/role", adminH.UpdateRole)
		})
	})

	// REST API (no CSRF; rate-limited; auth by session or API key).
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(mw.RateLimit(cfg.rateLimit))

		// Public
		r.Get("/tournaments", tournamentAPI.List)
		r.Get("/tournaments/{id}", tournamentAPI.Get)
		r.Get("/tournaments/{id}/players", playersAPI.List)
		r.Get("/tournaments/{id}/rounds", roundsAPI.ListRounds)
		r.Get("/tournaments/{id}/rounds/current", roundsAPI.GetCurrentRound)
		r.Get("/tournaments/{id}/rounds/{round}", roundsAPI.GetRound)
		r.Get("/tournaments/{id}/round-timer", roundTimerAPI.Get)
		r.Get("/tournaments/{id}/standings", roundsAPI.GetStandings)
		r.Get("/tournaments/{id}/playoff", playoffAPI.Get)
		r.Get("/tournaments/{id}/playoff/rounds/current", playoffAPI.GetCurrentRound)
		r.Get("/tournaments/{id}/staff", staffAPI.List)

		r.Get("/players/{name}/stats", statsAPI.GetStats)
		r.Get("/players/{name}/matches", statsAPI.ListMatches)
		r.Get("/players/{name}/head-to-head", statsAPI.ListHeadToHead)

		// Authenticated (session or API key)
		r.Group(func(r chi.Router) {
			r.Use(mw.RequireAuth)

			r.Get("/users/me", usersAPI.GetMe)
			r.Get("/users/me/stats", statsAPI.GetMyStats)
			r.Patch("/users/me", usersAPI.UpdateMe)
			r.Post("/users/me/api-keys", usersAPI.CreateAPIKey)
			r.Get("/users/me/api-keys", usersAPI.ListAPIKeys)
			r.Delete("/users/me/api-keys/{id}", usersAPI.DeleteAPIKey)

			r.Post("/tournaments/{id}/players", playersAPI.Register)
			r.Delete("/tournaments/{id}/players/me", playersAPI.Unregister)
			r.Get("/tournaments/{id}/players/me/decklist", playersAPI.GetDecklist)
			r.Put("/tournaments/{id}/players/me/decklist", playersAPI.SubmitDecklist)

			// Creation requires the global 'organizer' role.
			r.Group(func(r chi.Router) {
				r.Use(mw.RequireRole("organizer"))

				r.Post("/tournaments", tournamentAPI.Create)
			})

			// Per-tournament management. The per-tournament staff tier
			// (admin / co_organizer / judge) decides access.
			r.Patch("/tournaments/{id}", tournamentAPI.Update)
			r.Delete("/tournaments/{id}", tournamentAPI.Delete)
			r.Post("/tournaments/{id}/open-registration", tournamentAPI.OpenRegistration)
			r.Post("/tournaments/{id}/start", tournamentAPI.Start)
			r.Post("/tournaments/{id}/finish", tournamentAPI.Finish)
			r.Post("/tournaments/{id}/round-timer", roundTimerAPI.Post)
			r.Delete("/tournaments/{id}/round-timer", roundTimerAPI.Delete)

			r.Post("/tournaments/{id}/players/add", playersAPI.AddPlayer)
			r.Post("/tournaments/{id}/players/{pid}/drop", playersAPI.DropPlayer)
			r.Get("/tournaments/{id}/players/{pid}/decklist", playersAPI.GetPlayerDecklist)
			r.Get("/tournaments/{id}/registrations/{regID}/decklist", playersAPI.GetRegistrationDecklist)
			r.Put("/tournaments/{id}/registrations/{regID}/decklist", playersAPI.SetRegistrationDecklist)

			r.Post("/tournaments/{id}/rounds/current/results", roundsAPI.SubmitResults)
			r.Post("/tournaments/{id}/rounds/next", roundsAPI.NextRound)
			r.Post("/tournaments/{id}/rounds/{round}/results", roundsAPI.AmendResults)
			r.Put("/tournaments/{id}/rounds/{round}", roundsAPI.ReplaceRound)

			r.Post("/tournaments/{id}/playoff/start", playoffAPI.Start)
			r.Post("/tournaments/{id}/playoff/rounds/current/results", playoffAPI.SubmitResults)
			r.Post("/tournaments/{id}/playoff/rounds/next", playoffAPI.NextRound)
			r.Post("/tournaments/{id}/playoff/rounds/{round}/results", playoffAPI.AmendResults)
			r.Put("/tournaments/{id}/playoff/rounds/{round}", playoffAPI.ReplaceRound)

			r.Post("/tournaments/{id}/staff", staffAPI.Grant)
			r.Get("/tournaments/{id}/staff/search", staffAPI.Search)
			r.Patch("/tournaments/{id}/staff/{userID}", staffAPI.UpdateTier)
			r.Delete("/tournaments/{id}/staff/{userID}", staffAPI.Remove)

			// Admin-only
			r.Group(func(r chi.Router) {
				r.Use(mw.RequireRole("admin"))

				r.Get("/admin/users", adminAPI.ListUsers)
				r.Patch("/admin/users/{id}", adminAPI.UpdateUser)
			})
		})
	})

	return r, nil
}

// templateFuncs are exposed to all templates.
func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"deref": func(v interface{}) interface{} {
			switch p := v.(type) {
			case *string:
				if p == nil {
					return ""
				}
				return *p
			case *int:
				if p == nil {
					return 0
				}
				return *p
			case *int64:
				if p == nil {
					return int64(0)
				}
				return *p
			}
			return v
		},
		"derefInt": func(p *int) int {
			if p == nil {
				return 0
			}
			return *p
		},
		"mul100": func(v float64) float64 { return v * 100 },
		// pathEscape makes a display name safe to drop into a URL path.
		// Display names are unrestricted apart from a length cap, so they can
		// contain spaces and punctuation. A name containing a literal "/"
		// still will not round-trip, since it is indistinguishable from a
		// path separator once decoded.
		"pathEscape": url.PathEscape,
		// markdown renders a user-authored description as sanitized HTML.
		// This is the only place in the app where template escaping is
		// bypassed — see internal/markdown for why that is safe.
		"markdown": markdown.ToHTML,
		// markdownPlain strips the syntax for excerpts in list views.
		"markdownPlain": markdown.Plain,
	}
}

// loadTemplates parses the layout once and one parsed *Template per page,
// each containing its page + the shared layout. Reads from the embedded FS
// so the binary is self-contained.
func loadTemplates(tplFS fs.FS) (map[string]*template.Template, error) {
	layouts, err := fs.Glob(tplFS, "templates/layouts/*.html")
	if err != nil {
		return nil, err
	}
	// Partials hold {{define}} blocks shared between pages -- the result table
	// is rendered by both the manage dashboard and the round correction page.
	// They are parsed into every page's set rather than tracked per page,
	// which keeps adding one a matter of dropping in a file.
	partials, err := fs.Glob(tplFS, "templates/partials/*.html")
	if err != nil {
		return nil, err
	}
	pages, err := fs.Glob(tplFS, "templates/pages/*.html")
	if err != nil {
		return nil, err
	}
	out := map[string]*template.Template{}
	for _, page := range pages {
		name := path.Base(page)
		files := append([]string{}, layouts...)
		files = append(files, partials...)
		files = append(files, page)
		t, err := template.New(name).Funcs(templateFuncs()).ParseFS(tplFS, files...)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		out[name] = t
	}
	if len(out) == 0 {
		return nil, fs.ErrNotExist
	}
	return out, nil
}

// namedTemplate satisfies handlers.TemplateRenderer by dispatching ExecuteTemplate
// to the page-specific *template.Template, executing its "layout" block.
type namedTemplate struct {
	root map[string]*template.Template
}

func (n *namedTemplate) ExecuteTemplate(w io.Writer, name string, data interface{}) error {
	t, ok := n.root[name]
	if !ok {
		return fmt.Errorf("template %q not found", name)
	}
	return t.ExecuteTemplate(w, "layout", data)
}
