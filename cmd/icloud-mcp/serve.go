package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/rossetv/icloud-mcp/internal/access"
	"github.com/rossetv/icloud-mcp/internal/added"
	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/marker"
	"github.com/rossetv/icloud-mcp/internal/mcp"
	"github.com/rossetv/icloud-mcp/internal/messages"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/heic"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/native/places"
	"github.com/rossetv/icloud-mcp/internal/notes"
	"github.com/rossetv/icloud-mcp/internal/page"
	"github.com/rossetv/icloud-mcp/internal/server"
	"github.com/rossetv/icloud-mcp/internal/transcribe"
	"github.com/rossetv/icloud-mcp/internal/upload"
	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	readTimeout  = 15 * time.Second
	shutdownWait = 15 * time.Second
	// Messages and Calendar may read a staged file after a call that did not end well, so it is kept
	// this long, which is also as long as a call may take.
	sweepEvery   = time.Minute
	stagedMaxAge = 10 * time.Minute
	// writeSlack is added to the call timeout. The write deadline runs from the end
	// of the headers, so it covers reading the body, the front's wait past the
	// call timeout, and writing the answer.
	writeSlack = readTimeout + server.CallMargin + 5*time.Second
)

// useContainerTemp makes os.TempDir the container's own folder. App Sandbox set-up
// changes TMPDIR too late for Go to see it, and Go's copy names a forbidden folder.
func useContainerTemp(realHome, dataHome string) error {
	if dataHome == realHome {
		return nil
	}
	return os.Setenv("TMPDIR", filepath.Join(dataHome, "tmp"))
}

// starter is where serve gets what it works with; tests replace it.
type starter struct {
	load      func() (config.Config, error)
	openAudit func(path string) (*audit.Log, error)
	// Only asked for when Find My is on: the way to the keeper that meets the
	// code requirement, and the words for a location.
	keeper func(requirement string) findmy.Caller
	words  func(ctx context.Context, latitude, longitude float64) (places.Spot, error)
	// Only asked for with the Cloudflare sign-in.
	access func(teamDomain, audience string, allowedEmails []string, opts ...access.Option) (*access.Checker, error)
}

func serve(ctx context.Context, st starter, p permissions, log *slog.Logger) error {
	cfg, err := st.load()
	if err != nil {
		return fmt.Errorf("config is not right:\n%w", err)
	}
	addr, err := listenAddr(cfg.Listen, cfg.AllowNonLoopback)
	if err != nil {
		return err
	}
	home, err := config.RealHome()
	if err != nil {
		return err
	}
	// Under the App Sandbox these are the app's own container.
	dataHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	if err := useContainerTemp(home, dataHome); err != nil {
		return err
	}

	auditLog, err := st.openAudit(cfg.AuditLog)
	if err != nil {
		return fmt.Errorf("audit log: %w", err)
	}
	defer func() { _ = auditLog.Close() }()

	data := filepath.Join(dataHome, "Library", "Application Support", "icloud-mcp")
	markers, err := marker.Open(filepath.Join(data, "markers"))
	if err != nil {
		return fmt.Errorf("markers: %w", err)
	}
	contactsByClaude := added.Open(filepath.Join(data, "contacts-by-claude.json"))

	mailScript, err := mailapp.Compile()
	if err != nil {
		return fmt.Errorf("mail script: %w", err)
	}
	notesScript, err := osa.Compile("Notes", notes.Source())
	if err != nil {
		return fmt.Errorf("notes script: %w", err)
	}
	sender, err := messages.NewSender()
	if err != nil {
		return fmt.Errorf("messages script: %w", err)
	}

	stageDir := os.TempDir()
	events := eventkit.New()
	mailStore := lazyMail{newLazy("mail", "Mail has no data on this Mac; set up an account in Mail first",
		func() (*mail.Store, error) { return mail.Open(home) }, log)}
	messageStore := lazyMessages{newLazy("messages", "Messages has no history on this Mac; sign in to Messages first",
		func() (*messages.Store, error) {
			s, err := messages.Open(home)
			if err == nil && cfg.TranscribeURL != "" {
				s.Transcribe = transcribe.New(cfg.TranscribeURL).Transcribe
			}
			return s, err
		}, log)}
	driveStore := lazyDrive{newLazy("drive", "iCloud Drive is not turned on for this Mac",
		func() (*drive.Drive, error) { return drive.New(home) }, log)}

	// Neither holds its folder against the sweep: what a call leaves there is for it to take.
	stageWith := func(name string, fill func(string) error) (string, func(), error) {
		return mailapp.StageWith(stageDir, name, fill)
	}
	stage := func(name string, data []byte) (string, func(), error) {
		return stageWith(name, func(p string) error { return os.WriteFile(p, data, 0o600) })
	}
	removeCopy := func(p string) {
		if mailapp.RemoveCopy(stageDir, p) != nil {
			log.Warn("old temporary files could not be removed")
		}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	// Only now is it certain that no other copy of the program is using its files there.
	if err := mailapp.ClearStale(stageDir); err != nil {
		log.Warn("old temporary files could not be removed")
	}
	// Whichever doors are set now, no waiting file of an earlier run stays, nor one of this run after it.
	clearWaiting := func() {
		if waiting.Clear(stageDir) != nil {
			log.Warn("waiting files could not be removed")
		}
	}
	clearWaiting()
	defer clearWaiting()
	// Without a secret for either door this app takes no file, and handed stays nil.
	var handed *waiting.Store
	var dropLink, uploadURL string
	if cfg.DropSecret.IsSet() {
		dropLink = cfg.OwnDropLink()
	}
	if cfg.UploadSecret.IsSet() {
		uploadURL = cfg.UploadURL()
	}
	if dropLink != "" || uploadURL != "" {
		if handed, err = waiting.New(stageDir); err != nil {
			return err
		}
		go handed.Run(ctx)
	}
	uploads := upload.New(cfg.UploadLinks, cfg.UploadLocalRoutes).WithDropSecret(cfg.DropSecret)
	// Before the tools are made: the copy tools say whether a photo is made smaller.
	heic.UseHelper(cfg.HEICHelper)
	copies := mcp.NewCopies(uploads, cfg.JPEGFor, dropLink, handed)
	mailer := mailapp.New(mailScript)

	var keeper findmy.Caller
	if cfg.FindMy.On {
		keeper = st.keeper(cfg.FindMyKeeper)
	}

	timeout := time.Duration(cfg.Limits.CallTimeoutSeconds) * time.Second
	handler, err := mcp.New(mcp.Deps{
		Version:         version,
		Audit:           auditLog,
		Logger:          log,
		CallTimeout:     timeout,
		MaxRequestBytes: cfg.Limits.MaxRequestBytes,
		Tools: []mcp.Register{
			mcp.MailTools(mailStore, mailer, markers, stageDir, copies),
			mcp.CalendarTools(events, places.Find, mcp.EventFiles{Drive: driveStore, Mail: mailStore, Handed: handed, Stage: stageWith, RemoveCopy: removeCopy}),
			mcp.ReminderTools(events, places.Find),
			mcp.ContactTools(mcp.NativeContacts{}, contactsByClaude),
			mcp.NoteTools(notes.New(notesScript)),
			mcp.DriveTools(driveStore, copies),
			mcp.MessageTools(messageStore, sender, markers, stage, copies),
			mcp.HandedTools(handed, dropLink, uploadURL, mailer, messageStore, sender, contacts.Names, contactsByClaude),
			mcp.FindMyTools(keeper, places.Find, st.words),
		},
	})
	if err != nil {
		return err
	}

	opts := server.Options{
		PublicHost:        cfg.PublicHost,
		MaxRequestBytes:   cfg.Limits.MaxRequestBytes,
		MaxResponseBytes:  cfg.Limits.MaxResponseBytes,
		MemoryLimit:       debug.SetMemoryLimit(-1),
		CallTimeout:       timeout,
		RequestsPerMinute: cfg.Limits.RequestsPerMinute,
		Logger:            log,
	}
	if cfg.GatewaySecret.IsSet() {
		opts.GatewaySecret = []byte(cfg.GatewaySecret.Reveal())
	}
	switch cfg.Auth.Mode {
	case config.ModeToken:
		opts.Token = []byte(cfg.Auth.Token.Reveal())
	case config.ModeCloudflare:
		cf := cfg.Auth.Cloudflare
		checker, err := st.access(cf.TeamDomain, cf.Audience, cf.AllowedEmails)
		if err != nil {
			return err
		}
		opts.Access = checker
		if cf.PageAudience != "" {
			opts.Page = page.New(keeper, cfg.PublicHost, server.EmailFrom)
			opts.PageAccess = checker.For(cf.PageAudience)
		}
	}
	opts.Drop = handed
	if cfg.DropSecret.IsSet() {
		opts.DropSecret = []byte(cfg.DropSecret.Reveal())
	}
	if cfg.UploadSecret.IsSet() {
		opts.UploadSecret = []byte(cfg.UploadSecret.Reveal())
	}
	front, err := server.New(opts, handler)
	if err != nil {
		return err
	}

	go sweepStaged(ctx, stageDir, sweepEvery, stagedMaxAge, time.Now, handed, log)
	if cfg.HEICHelper {
		go checkHelper(ctx, log)
	}
	srv := httpServer(front, timeout, log)
	go askUndecided(ctx, p, log)
	log.Info("serving", "listen", ln.Addr().String(), "auth", cfg.Auth.Mode)
	return run(ctx, srv, ln, log)
}

// sweepStaged removes staged folders older than maxAge every interval until ctx ends, and says once
// of each staged or waiting copy that is older than any should be. handed may be nil.
func sweepStaged(ctx context.Context, dir string, every, maxAge time.Duration, now func() time.Time, handed *waiting.Store, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	said := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			at := now()
			if err := mailapp.ClearOlder(dir, maxAge, at); err != nil {
				log.Warn("old temporary files could not be removed")
			}
			old := mailapp.Older(dir, waiting.TooOld, at)
			if handed != nil {
				old = append(old, handed.Old(at)...)
			}
			for _, p := range old {
				if !said[p] {
					said[p] = true
					log.Warn("waiting copy too old")
				}
			}
		}
	}
}

// checkHelper says once whether the photo helper converts. A photo it cannot convert is an error,
// so this only tells the owner early.
func checkHelper(ctx context.Context, log *slog.Logger) {
	if err := heic.CheckHelper(ctx); err != nil {
		log.Warn("the photo helper does not work", "error", err)
		return
	}
	log.Info("the photo helper works")
}

// listenAddr resolves the configured address to the one to bind, refusing
// anything but a loopback address unless allowNonLoopback is set. "localhost"
// is bound as 127.0.0.1 so a name lookup cannot move it.
func listenAddr(listen string, allowNonLoopback bool) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen address %q: %w", listen, err)
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", fmt.Errorf("listen address %q: the host must be an IP address or localhost", listen)
	}
	if !ip.IsLoopback() && !allowNonLoopback {
		return "", fmt.Errorf("listen address %q is not loopback; set allow_non_loopback to use it", listen)
	}
	return net.JoinHostPort(ip.String(), port), nil
}

func httpServer(h http.Handler, callTimeout time.Duration, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       readTimeout,
		WriteTimeout:      callTimeout + writeSlack,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

// run serves until ctx ends, then lets calls under way finish.
func run(ctx context.Context, srv *http.Server, ln net.Listener, log *slog.Logger) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("stopping")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
