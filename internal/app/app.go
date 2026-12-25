package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/services"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/web"
	"github.com/ofstudio/twux/pkg/noplog"
)

// App is the application.
type App struct {
	cfg      config.Config
	Store    store.Store
	Services *services.BroadcastService
	Server   *web.Server
	log      *slog.Logger
}

// New creates a new application with the given configuration.
func New(cfg config.Config) *App {
	return &App{
		cfg: cfg,
		log: noplog.Logger(),
	}
}

// WithLogger sets the logger.
func (a *App) WithLogger(log *slog.Logger) *App {
	a.log = log
	return a
}

// Init initializes the application without starting the HTTP server.
func (a *App) Init(_ context.Context) error {
	// Connect the database and store
	db, err := store.NewSQLite(a.cfg.DB.Filepath, a.cfg.DB.Version)
	if err != nil {
		return fmt.Errorf("failed to connect database: %w", err)
	}
	a.log.Info("Database connected", "file", a.cfg.DB.Filepath, "version", a.cfg.DB.Version)
	a.Store = store.NewSQLiteStore(db)

	// Initialize services
	auth := services.NewAuthService(a.cfg.Auth, a.Store).WithLogger(a.log)

	// Initialize broadcast service and clean up interrupted broadcasts
	a.Services = services.NewBroadcastService(a.cfg.Restream, a.Store).WithLogger(a.log)
	a.Services.Recover(context.Background())

	vkService := services.NewVKService(a.cfg.VK, a.Store, a.Services).WithLogger(a.log)

	// Initialize the web server
	a.Server = web.NewServer(a.cfg.HTTP, auth, vkService, a.Services).WithLogger(a.log)
	return nil
}

// Start starts the application.
// Application stops when the context is done.
func (a *App) Start(ctx context.Context) error {
	if err := a.Init(ctx); err != nil {
		return err
	}
	defer a.Close()
	defer a.Services.Shutdown()

	if err := a.Server.Start(ctx); err != nil {
		return err
	}
	return nil
}

// Close releases application resources.
func (a *App) Close() {
	if a.Store != nil {
		if err := a.Store.Close(); err != nil {
			a.log.Error("failed to close store: " + err.Error())
		}
		a.Store = nil
	}
}
