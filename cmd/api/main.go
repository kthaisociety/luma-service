package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"github.com/kthaisociety/luma-service/internal/config"
	"github.com/kthaisociety/luma-service/internal/database"
	"github.com/kthaisociety/luma-service/internal/handlers"
	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/lumamock"
	"github.com/kthaisociety/luma-service/internal/subscription"
)

func main() {
	// Best effort: in a container the variables are set directly and there's no .env.
	_ = godotenv.Load()

	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Connected but not used yet: whether it holds a sync or a cache is still open.
	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	if err := database.Migrate(ctx, db); err != nil {
		log.Fatal(err)
	}

	client := luma.New(cfg.LumaAPIKey, luma.DefaultBaseURL)
	if cfg.Mock() {
		// Every request goes to the in-process mock, never the network: mock mode can't reach Luma, and
		// the real LUMA_API_KEY isn't used even if one is set.
		client = luma.NewWithTransport(lumamock.APIKey, "http://luma-mock.invalid", lumamock.New().Transport())
		log.Printf("WARNING: LUMA_UPSTREAM=mock (%s): serving the synthetic calendar, tier %s; nothing reaches Luma", cfg.AppEnv, cfg.LumaCommunityTierID)
	}
	router := handlers.NewRouter(handlers.Deps{
		Luma:             client,
		Tags:             client,
		PingDB:           func(ctx context.Context) error { return database.Ping(ctx, db) },
		ServiceSecret:    cfg.ServiceSecret,
		WriteSecret:      cfg.WriteSecret,
		TagWritesEnabled: cfg.TagWritesEnabled,
		CommunityTierID:  cfg.LumaCommunityTierID,
		Subscriber: &subscription.Service{Luma: client, Locker: database.AdvisoryLocker{DB: db},
			TierID: cfg.LumaCommunityTierID},
		SubscribeSecret:      cfg.SubscribeSecret,
		SubscriptionsEnabled: cfg.CommunitySubscriptionsEnabled,
	})
	if cfg.CommunitySubscriptionsEnabled {
		log.Printf("community subscriptions ENABLED: the website backend can add members to tier %s", cfg.LumaCommunityTierID)
	} else {
		log.Printf("community subscriptions disabled (LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED)")
	}
	if cfg.TagWritesEnabled {
		log.Printf("tag writes ENABLED: callers with the write secret can change Luma tags")
	} else {
		log.Printf("tag writes disabled (LUMA_TAG_WRITES_ENABLED)")
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort(cfg.Host, cfg.Port),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("luma-service listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}
