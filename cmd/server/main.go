package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/limao/mailsendbox/internal/application"
	"github.com/limao/mailsendbox/internal/config"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	configuration, err := config.Load()
	if err != nil {
		return err
	}
	if err := config.ValidateServer(configuration); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go restoreSignalBehavior(ctx, stop)
	app, err := application.New(ctx, configuration)
	if err != nil {
		return err
	}
	return app.Run(ctx, configuration.HTTPAddr, 15*time.Second)
}

func restoreSignalBehavior(ctx context.Context, stop func()) {
	<-ctx.Done()
	stop()
}
