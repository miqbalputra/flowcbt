package server

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/admin"
	"flowcbt/backend/internal/attempt"
	"flowcbt/backend/internal/authz"
	"flowcbt/backend/internal/audit"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/billing"
	"flowcbt/backend/internal/billing/provider/mayar"
	"flowcbt/backend/internal/billing/provider/midtrans"
	"flowcbt/backend/internal/billing/provider/mock"
	"flowcbt/backend/internal/classroom"
	"flowcbt/backend/internal/exam"
	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/notify"
	"flowcbt/backend/internal/platform"
	"flowcbt/backend/internal/questionbank"
	"flowcbt/backend/internal/realtime"
	"flowcbt/backend/internal/report"
	"flowcbt/backend/internal/retention"
	"flowcbt/backend/internal/student"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps berisi semua layanan yang di-wire ke router.
type Deps struct {
	Cfg     platform.Config
	Log     *slog.Logger
	DB      *platform.DB
	Storage platform.Storage
	Mailer  platform.Mailer
	Limiter platform.RateLimiter
	Metrics *platform.Metrics
	Clock   platform.Clock
	Audit   *audit.Writer
	Hub     *realtime.Hub

	Auth         *auth.Service
	Classroom    *classroom.Service
	Student      *student.Service
	QuestionBank *questionbank.Service
	Exam         *exam.Service
	Attempt      *attempt.Service
	Report       *report.Service
	Billing      *billing.Service
	Admin        *admin.Service
	Notify       *notify.Service
	Retention    *retention.Service

	// handler attempt yang dipasang manual (dipisah peran)
	AttemptStart            http.HandlerFunc
	AttemptRegrade          http.HandlerFunc
	AttemptGet              http.HandlerFunc
	AttemptSync             http.HandlerFunc
	AttemptSubmit           http.HandlerFunc
	AttemptViolations       http.HandlerFunc
	AttemptResult           http.HandlerFunc
	AttemptGrading          http.HandlerFunc
	AttemptPutScore         http.HandlerFunc
	AttemptCheatingDecision http.HandlerFunc
}

func NewDeps(cfg platform.Config, log *slog.Logger) *Deps {
	ctx := context.Background()
	clock := platform.NewClock()
	db, err := platform.NewDB(ctx, cfg)
	if err != nil {
		log.Error("db", "err", err)
		return nil
	}
	// B-12: fail-fast nyata — pool DB baru diverifikasi saat startup, bukan saat request pertama.
	for name, pool := range map[string]*pgxpool.Pool{"app": db.App, "system": db.System} {
		if err := pool.Ping(ctx); err != nil {
			log.Error("db ping", "pool", name, "err", err)
			db.Close()
			return nil
		}
	}
	storage, err := platform.NewStorage(cfg)
	if err != nil {
		log.Error("storage", "err", err)
		return nil
	}
	mailer := platform.NewMailer(cfg, log)
	limiter := platform.NewRateLimiter(cfg.RedisURL, cfg.Env == "production")
	metrics := platform.NewMetrics()
	aud := audit.New()
	hub := realtime.NewHub()

	issuer := &auth.Issuer{
		DB: db, Clock: clock, Secret: []byte(cfg.JWTSecret),
		AccessTTL: cfg.JWSAccessTTL, RefreshTTL: cfg.JWTRefreshTTL,
	}
	authSvc := &auth.Service{
		DB: db, Clock: clock, Mailer: mailer, Limiter: limiter, Audit: aud,
		Issuer: issuer, Cfg: cfg,
	}
	if cfg.GoogleClientID != "" {
		authSvc.Google = auth.GoogleTokeninfoVerifier{ClientID: cfg.GoogleClientID}
	}

	notifySvc := &notify.Service{DB: db, Mailer: mailer}

	var provider billing.PaymentProvider
	switch cfg.PaymentProvider {
	case "midtrans":
		provider = &midtrans.Provider{ServerKey: cfg.MidtransServerKey, ClientKey: cfg.MidtransClientKey, IsProduction: cfg.MidtransIsProduction}
	case "mayar":
		provider = &mayar.Provider{APIKey: cfg.MayarAPIKey}
	default:
		provider = &mock.Provider{BaseURL: cfg.PublicBaseURL}
	}
	billingSvc := &billing.Service{
		DB: db, Audit: aud, Clock: clock, Mailer: mailer, Provider: provider,
		Notify: func(ctx context.Context, tenantID, userID, typ, title, body string, data map[string]any) {
			notifySvc.NotifyUser(ctx, tenantID, userID, typ, title, body, data)
		},
	}

	studentSvc := &student.Service{DB: db, Audit: aud, Clock: clock, Limits: billingSvc}
	qbSvc := &questionbank.Service{DB: db, Audit: aud, Clock: clock, Media: storage, Quota: billingSvc}
	examSvc := &exam.Service{DB: db, Audit: aud, Clock: clock, Billing: billingSvc}
	attemptSvc := &attempt.Service{DB: db, Audit: aud, Clock: clock}
	reportSvc := &report.Service{DB: db, Hub: hub, Clock: clock}
	// B-07: aktivitas siswa langsung memicu update SSE laporan live.
	attemptSvc.OnLiveChange = func(ctx context.Context, tenantID, examID string) {
		reportSvc.PublishLive(tenantID, examID)
	}
	adminSvc := &admin.Service{DB: db, Clock: clock, Audit: aud}
	retentionSvc := &retention.Service{DB: db, Audit: aud, Mailer: mailer, Storage: storage, Log: log, Clock: clock}

	return &Deps{
		Cfg: cfg, Log: log, DB: db, Storage: storage, Mailer: mailer,
		Limiter: limiter, Metrics: metrics, Clock: clock, Audit: aud, Hub: hub,
		Auth: authSvc, Classroom: &classroom.Service{DB: db, Audit: aud},
		Student: studentSvc, QuestionBank: qbSvc, Exam: examSvc, Attempt: attemptSvc,
		Report: reportSvc, Billing: billingSvc, Admin: adminSvc, Notify: notifySvc, Retention: retentionSvc,
		AttemptStart:            attemptSvc.StartHandler(),
		AttemptRegrade:          attemptSvc.RegradeHandler(),
		AttemptGet:              attemptSvc.GetHandler(),
		AttemptSync:             attemptSvc.SyncHandler(),
		AttemptSubmit:           attemptSvc.SubmitHandler(),
		AttemptViolations:       attemptSvc.ViolationsHandler(),
		AttemptResult:           attemptSvc.ResultHandler(),
		AttemptGrading:          attemptSvc.GradingHandler(),
		AttemptPutScore:         attemptSvc.PutScoreHandler(),
		AttemptCheatingDecision: attemptSvc.CheatingDecisionHandler(),
	}
}

// Router membangun seluruh route API (/api/v1) + healthz (PRD Bagian 9, 11.1).
func Router(d *Deps) http.Handler {
	httpx.SetJWTSecret(d.Cfg.JWTSecret)
	r := chi.NewRouter()
	r.Use(httpx.RequestID())
	// C-05: metrik HTTP (route/status) untuk dashboard & alerting.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			route := chi.RouteContext(r.Context()).RoutePattern()
			d.Metrics.Inc("http_requests_total", platform.HTTPLabel(r.Method, route, ww.Status()))
		})
	})
	r.Use(httpx.Recoverer(d.Log))
	r.Use(httpx.Logger(d.Log))
	// CORS: allowlist origin dari CORS_ALLOWED_ORIGINS (wajib di produksi, lihat platform.Config.Validate).
	// Bearer token dikirim lewat header, bukan cookie → AllowCredentials false; wildcard hanya untuk dev tanpa cookie.
	corsOrigins := d.Cfg.CORSAllowedOrigins
	if len(corsOrigins) == 0 {
		corsOrigins = []string{"*"} // dev: tidak ada cookie, wildcard aman
	}
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   corsOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "Idempotency-Key", "X-Requested-With"},
		AllowCredentials: false,
		MaxAge:           600,
	}))

	// C-02: liveness tidak boleh bergantung pada DB — jika DB mati dan liveness gagal,
	// orkestrator akan memantulkan pod yang sebenarnya sedang mencoba recover.
	r.Get("/livez", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": d.Clock.Now()})
	})
	// C-05: exposition Prometheus (counter/gauge ringan, tanpa dependency).
	// Bila INTERNAL_TOKEN di-set (selalu di produksi), endpoint ini juga diproteksi.
	r.Get("/metrics", d.internalHandler(func(w http.ResponseWriter, r *http.Request) {
		if d.Metrics == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if d.Hub != nil {
			d.Metrics.Set("sse_dropped_total", float64(d.Hub.DroppedCount()))
		}
		d.Metrics.Handler()(w, r)
	}))
	// /healthz dipertahankan sebagai alias liveness untuk konfigurasi lama.
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": d.Clock.Now()})
	})
	// readiness: probe DB. Gagal → 503, orkestrator tidak mengirim traffic.
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		var one int
		err := d.DB.WithSystemTx(r.Context(), func(tx pgx.Tx) error {
			return tx.QueryRow(r.Context(), `SELECT 1`).Scan(&one)
		})
		if err != nil || one != 1 {
			d.Log.Warn("readiness failed", "err", err)
			httpx.WriteError(w, httpx.Err("NOT_READY", "database belum siap", http.StatusServiceUnavailable))
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ready", "db": "ok"})
	})
	r.Get("/internal/active-exams", d.internalHandler(func(w http.ResponseWriter, r *http.Request) {
		var n int
		_ = d.DB.WithSystemTx(r.Context(), func(tx pgx.Tx) error {
			return tx.QueryRow(r.Context(),
				`SELECT count(*) FROM exams WHERE status='published' AND open_at <= now() AND close_at >= now()`).Scan(&n)
		})
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"active_exams": n})
	}))

	r.Route("/api/v1", func(r chi.Router) {
		// B-06: middleware rate-limit terpasang (sebelumnya hanya didefinisikan).
		r.Use(rateLimitByPath(d.Limiter))
		d.Auth.Routes(r)
		d.Billing.RoutesPublic(r) // /plans & webhook publik

		// Rute guru/admin tenant
		r.Group(func(r chi.Router) {
			r.Use(httpx.AuthN())
			r.Use(httpx.RequireTenant())
			r.Use(httpx.RequireRole("owner", "teacher"))
			r.Use(authz.Middleware(d.DB)) // scope kelas guru (teacher_class_assignments)
			d.Classroom.Routes(r)
			d.Student.Routes(r)
			// Kelola guru hanya untuk owner (least privilege)
			r.Route("/teachers", func(r chi.Router) {
				r.Use(httpx.RequireRole("owner"))
				r.Get("/", d.Auth.ListTeachersHandler())
				r.Post("/invite", d.Auth.InviteTeacherHandler())
				r.Put("/{id}/classes", d.Auth.SetTeacherClassesHandler())
				r.Post("/{id}/disable", d.Auth.DisableTeacherHandler())
			})
			d.QuestionBank.Routes(r)
			d.Report.Routes(r)
			d.Billing.RoutesAuthed(r)
			r.Get("/notifications", func(w http.ResponseWriter, r *http.Request) {
				rows, err := d.Notify.List(r.Context(), httpx.TenantIDFrom(r.Context()), httpx.ActorIDFrom(r.Context()))
				if err != nil {
					httpx.WriteError(w, err)
					return
				}
				httpx.WriteJSON(w, http.StatusOK, rows)
			})
		})

		// /exams dan /attempts dipasang sekali, dengan pemisahan peran per rute
		r.Route("/exams", func(r chi.Router) {
			r.Use(httpx.AuthN())
			r.Group(func(r chi.Router) {
				r.Use(httpx.RequireRole("student"))
				r.Post("/{id}/start", d.AttemptStart)
			})
			r.Group(func(r chi.Router) {
				r.Use(httpx.RequireTenant())
				r.Use(httpx.RequireRole("owner", "teacher"))
				r.Use(authz.Middleware(d.DB))
				d.Exam.Routes(r)
				r.Post("/{id}/regrade", d.AttemptRegrade)
				r.Get("/{id}/attempts", d.Report.AttemptsHandler())
			})
		})
		r.Route("/attempts", func(r chi.Router) {
			r.Use(httpx.AuthN())
			// GET /{id} dipakai siswa (pemulihan, cek kepemilikan di handler) dan guru;
			// didaftarkan sekali agar tidak tertimpa grup guru (RequireTenant menolak student).
			r.Group(func(r chi.Router) {
				r.Use(httpx.RequireRole("student", "owner", "teacher"))
				r.Get("/{id}", d.AttemptGet)
			})
			r.Group(func(r chi.Router) {
				r.Use(httpx.RequireRole("student"))
				r.Post("/{id}/answers:sync", d.AttemptSync)
				r.Post("/{id}/submit", d.AttemptSubmit)
				r.Post("/{id}/violations", d.AttemptViolations)
				r.Get("/{id}/result", d.AttemptResult)
			})
			r.Group(func(r chi.Router) {
				r.Use(httpx.RequireTenant())
				r.Use(httpx.RequireRole("owner", "teacher"))
				r.Use(authz.Middleware(d.DB))
				r.Get("/{id}/grading", d.AttemptGrading)
				r.Put("/{id}/answers/{qid}/score", d.AttemptPutScore)
				r.Put("/{id}/cheating-decision", d.AttemptCheatingDecision)
			})
		})

		// Rute siswa (/me/exams)
		r.Group(func(r chi.Router) {
			r.Use(httpx.AuthN())
			r.Use(httpx.RequireRole("student"))
			d.Attempt.Routes(r)
		})

		// Super Admin
		r.Group(func(r chi.Router) {
			r.Use(httpx.AuthN())
			r.Use(httpx.RequireRole("super_admin"))
			d.Admin.Routes(r)
		})
	})
	return r
}

// rateLimitByPath memasang pembatasan global pada rute yang rawan disalahgunakan.
// Service-level limiter (login/guest) tetap berjalan dengan ambang lebih ketat.
func rateLimitByPath(rl platform.RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Path
			var limit int
			var window time.Duration
			var key string
			switch {
			case strings.HasPrefix(p, "/api/v1/auth/"):
				limit, window = 30, 10*time.Minute
				key = "auth|" + clientIP(r)
			case strings.Contains(p, "/webhooks/"):
				limit, window = 120, time.Minute
				key = "webhook|" + clientIP(r)
			case strings.HasSuffix(p, "/answers:sync"):
				limit, window = 180, time.Minute
				key = "sync|" + clientIP(r)
			default:
				next.ServeHTTP(w, r)
				return
			}
			ok, retry := rl.Allow(r.Context(), key, limit, window)
			if !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
				httpx.WriteError(w, httpx.TooManyRequests("terlalu banyak permintaan, coba lagi nanti"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// clientIP: kunci rate-limit memakai hop X-Forwarded-For TERAKHIR hanya bila
// RemoteAddr adalah proxy privat tepercaya; koneksi publik langsung memakai
// RemoteAddr (XFF dari klien tidak dipercaya — anti-spoof).
func clientIP(r *http.Request) string {
	return httpx.ClientIP(r)
}

// internalHandler memproteksi endpoint /internal/* dan /metrics: selama INTERNAL_TOKEN
// di-set (wajib di produksi, dipakai deploy freeze Coolify — PRD 18.7), wajib bearer token.
// Tanpa token terkonfigurasi (dev murni), endpoint tetap terbuka.
func (d *Deps) internalHandler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.Cfg.InternalToken != "" {
			got := ""
			if h := r.Header.Get("Authorization"); len(h) > 7 && h[:7] == "Bearer " {
				got = h[7:]
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(d.Cfg.InternalToken)) != 1 {
				d.Log.Warn("internal endpoint diakses tanpa token valid", "ip", r.RemoteAddr)
				httpx.WriteError(w, httpx.Unauthorized("token internal tidak valid"))
				return
			}
		}
		next(w, r)
	}
}
