// Command fared serves fare quotes and payments: gRPC on GRPC_ADDR and the
// REST gateway on HTTP_ADDR.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"fareledger/internal/db"
	"fareledger/internal/grpcapi"
	"fareledger/internal/ledger"
	"fareledger/internal/payments"
	"fareledger/internal/pricing"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	grpcAddr, httpAddr := env("GRPC_ADDR", ":9090"), env("HTTP_ADDR", ":8081")

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	rdb := redis.NewClient(&redis.Options{Addr: env("REDIS_ADDR", "localhost:26379")})
	defer rdb.Close()

	cache, err := pricing.NewCache(ctx, pool, log)
	if err != nil {
		return err
	}
	go cache.Run(ctx)

	quoter := pricing.NewQuoter(cache, rdb, log)
	if ttl := os.Getenv("QUOTE_TTL"); ttl != "" {
		if quoter.QuoteTTL, err = time.ParseDuration(ttl); err != nil {
			return err
		}
	}
	pay := payments.New(pool, ledger.New(pool), quoter)
	api := grpcapi.New(quoter, cache, pay, func(ctx context.Context, r pricing.Rule) (pricing.Rule, error) {
		return pricing.PublishRule(ctx, pool, r)
	})

	gs := grpc.NewServer(grpc.UnaryInterceptor(grpcapi.Interceptor(log)))
	api.Register(gs)
	hs := health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)
	reflection.Register(gs) // for grpcurl / ghz

	lis, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		return err
	}
	errc := make(chan error, 2)
	go func() { errc <- gs.Serve(lis) }()

	gw, err := grpcapi.Gateway(ctx, lis.Addr().String())
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", gw)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	hsrv := &http.Server{Addr: httpAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { errc <- hsrv.ListenAndServe() }()
	log.Info("fared listening", "grpc", grpcAddr, "http", httpAddr)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	hs.Shutdown() // report NOT_SERVING so load balancers drain us
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = hsrv.Shutdown(shutdownCtx)
	done := make(chan struct{})
	go func() { gs.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-shutdownCtx.Done():
		gs.Stop()
	}
	return nil
}
