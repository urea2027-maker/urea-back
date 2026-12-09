// Command server runs the API on your machine, for development and for pointing the front-end at it.
//
//	go run ./cmd/server                       # in-memory data with the demo fleet, demo users, port 8080
//	STORE=dynamo DYNAMODB_ENDPOINT=http://localhost:8000 DYNAMODB_CREATE_TABLE=1 go run ./cmd/server
//
// It refuses to start with the in-memory store or the development login when APP_ENV=prod.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/urea2027-maker/urea-back/internal/auth"
	"github.com/urea2027-maker/urea-back/internal/auth/cognito"
	"github.com/urea2027-maker/urea-back/internal/auth/devauth"
	"github.com/urea2027-maker/urea-back/internal/httpapi"
	"github.com/urea2027-maker/urea-back/internal/photos/devphotos"
	"github.com/urea2027-maker/urea-back/internal/photos/s3photos"
	"github.com/urea2027-maker/urea-back/internal/seeddata"
	"github.com/urea2027-maker/urea-back/internal/service"
	"github.com/urea2027-maker/urea-back/internal/store"
	"github.com/urea2027-maker/urea-back/internal/store/dynamo"
	"github.com/urea2027-maker/urea-back/internal/store/memstore"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if err := run(log); err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := env("ADDR", ":8080")
	publicURL := env("PUBLIC_URL", "http://localhost:8080")
	storeKind, authKind := env("STORE", "memory"), env("AUTH", "dev")
	if env("APP_ENV", "dev") == "prod" && (storeKind != "dynamo" || authKind != "cognito") {
		return errors.New("APP_ENV=prod needs STORE=dynamo and AUTH=cognito; the in-memory store and the development login are not for production")
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	endpoint := os.Getenv("DYNAMODB_ENDPOINT")

	var st store.Store
	switch storeKind {
	case "memory":
		mem := memstore.New()
		if err := seeddata.Apply(ctx, mem, seeddata.DemoCompany, seeddata.Demo()); err != nil {
			return err
		}
		st = mem
		log.Info("in-memory store with the demo fleet; data is lost on restart")
	case "dynamo":
		table := env("TABLE_NAME", "urea-local")
		dcfg := cfg
		if endpoint != "" && os.Getenv("AWS_ACCESS_KEY_ID") == "" { // DynamoDB Local accepts any keys
			dcfg.Credentials = credentials.NewStaticCredentialsProvider("local", "local", "")
		}
		client := dynamodb.NewFromConfig(dcfg, func(o *dynamodb.Options) {
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
			}
		})
		if os.Getenv("DYNAMODB_CREATE_TABLE") == "1" {
			if err := dynamo.CreateTable(ctx, client, table); err != nil {
				return err
			}
			if os.Getenv("SEED_DEMO") == "1" {
				if err := seeddata.Apply(ctx, dynamo.New(client, table), seeddata.DemoCompany, seeddata.Demo()); err != nil {
					return err
				}
			}
		}
		st = dynamo.New(client, table)
	default:
		return fmt.Errorf("STORE must be memory or dynamo, got %q", storeKind)
	}

	var a auth.Authenticator
	var userDirectory service.UserDirectory
	switch authKind {
	case "dev":
		devAuth := devauth.New(devauth.DemoUsers())
		a = devAuth
		userDirectory = devAuth
		log.Warn("development login: demo@urea.com, driver@urea.com, maintenance@urea.com, password " + devauth.DemoPassword)
	case "cognito":
		idp := cognitoidentityprovider.NewFromConfig(cfg)
		poolID := env("COGNITO_USER_POOL_ID", "")
		a, err = cognito.New(cognito.Config{
			Region: cfg.Region, UserPoolID: poolID, ClientID: env("COGNITO_CLIENT_ID", ""), Client: idp, Log: log,
		})
		if err != nil {
			return err
		}
		userDirectory, err = cognito.NewUserDirectory(poolID, idp)
		if err != nil {
			return err
		}
	default:
		return fmt.Errorf("AUTH must be dev or cognito, got %q", authKind)
	}

	extra := map[string]http.Handler{}
	var photos service.Photos
	if bucket := os.Getenv("PHOTOS_BUCKET"); bucket != "" {
		photos = s3photos.New(bucket, s3.NewFromConfig(cfg))
	} else {
		dev := devphotos.New(publicURL)
		photos, extra[devphotos.Prefix] = dev, dev.Handler()
	}

	svc := service.New(service.Config{Store: st, Photos: photos, UserDirectory: userDirectory, Log: log})
	h, err := httpapi.New(httpapi.Deps{
		Svc: svc, Auth: a, Log: log, Extra: extra,
		CORSOrigins: strings.Split(env("CORS_ORIGINS", "http://localhost:5173,http://127.0.0.1:5173"), ","),
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 40 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", addr, "store", storeKind, "auth", authKind)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
