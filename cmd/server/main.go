package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/limao/mailsendbox/internal/cache/redis"
	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/config"
	"github.com/limao/mailsendbox/internal/httpapi"
	"github.com/limao/mailsendbox/internal/service"
	"github.com/limao/mailsendbox/internal/store/libsql"
)

func main() {
	configuration, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if err := config.ValidateServer(configuration); err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	database, err := libsql.Open(ctx, configuration.TursoURL, configuration.TursoAuthToken)
	if err != nil {
		log.Fatal(err)
	}
	defer database.Close()
	sessionCache, err := redis.New(configuration.RedisURL)
	if err != nil {
		log.Fatal(err)
	}
	defer sessionCache.Close()
	if err := service.Bootstrap(ctx, database, bootstrapConfig(configuration), clock.System{}); err != nil {
		log.Fatal(err)
	}
	auth, err := service.NewAuthService(database, sessionCache, clock.System{}, 24*time.Hour)
	if err != nil {
		log.Fatal(err)
	}
	nodes, err := service.NewNodeService(database, clock.System{})
	if err != nil {
		log.Fatal(err)
	}
	batches, err := service.NewBatchService(database, nodes, clock.System{}, configuration.MailDomain)
	if err != nil {
		log.Fatal(err)
	}
	codes, err := service.NewCodeService(database, clock.System{}, configuration.MailDomain, configuration.ActivationCodePepper)
	if err != nil {
		log.Fatal(err)
	}
	admins, err := service.NewAdminService(database)
	if err != nil {
		log.Fatal(err)
	}
	router := httpapi.NewRouter(auth, nodes, batches, codes, admins, sessionCache, httpapi.Config{
		AppEnv: configuration.AppEnv, PublicOrigin: configuration.PublicOrigin,
		SessionSecret: configuration.SessionSecret, SecureCookies: configuration.AppEnv == "production",
	})
	server := &http.Server{
		Addr: configuration.HTTPAddr, Handler: router,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func bootstrapConfig(configuration config.Config) service.BootstrapConfig {
	users := make([]service.BootstrapCredential, len(configuration.BootstrapUsers))
	for index, user := range configuration.BootstrapUsers {
		users[index] = service.BootstrapCredential{Username: user.Username, Password: user.Password}
	}
	return service.BootstrapConfig{
		Admin: service.BootstrapCredential{
			Username: configuration.BootstrapAdmin.Username,
			Password: configuration.BootstrapAdmin.Password,
		},
		Users: users,
	}
}
