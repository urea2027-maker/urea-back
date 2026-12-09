// Command lambda is the production entry point: the whole API behind API Gateway (HTTP API, payload
// v2) in one AWS Lambda function. It only knows the real implementations (DynamoDB, S3, Cognito);
// the in-memory store and the development login are not linked into this binary on purpose.
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/urea2027-maker/urea-back/internal/auth/cognito"
	"github.com/urea2027-maker/urea-back/internal/httpapi"
	"github.com/urea2027-maker/urea-back/internal/photos/s3photos"
	"github.com/urea2027-maker/urea-back/internal/service"
	"github.com/urea2027-maker/urea-back/internal/store/dynamo"
)

func main() {
	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	if err := run(log); err != nil {
		log.Error("startup failed", "err", err)
		os.Exit(1)
	}
}

func need(name string) string {
	v := os.Getenv(name)
	if v == "" {
		panic("missing environment variable " + name) // caught by run
	}
	return v
}

func run(log *slog.Logger) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &startupError{r}
		}
	}()
	ctx := context.Background()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	idp := cognitoidentityprovider.NewFromConfig(cfg)
	poolID := need("COGNITO_USER_POOL_ID")
	a, err := cognito.New(cognito.Config{
		Region: cfg.Region, UserPoolID: poolID, ClientID: need("COGNITO_CLIENT_ID"), Client: idp, Log: log,
	})
	if err != nil {
		return err
	}
	userDirectory, err := cognito.NewUserDirectory(poolID, idp)
	if err != nil {
		return err
	}
	svc := service.New(service.Config{
		Store:         dynamo.New(dynamodb.NewFromConfig(cfg), need("TABLE_NAME")),
		Photos:        s3photos.New(need("PHOTOS_BUCKET"), s3.NewFromConfig(cfg)),
		UserDirectory: userDirectory,
		Log:           log,
	})
	h, err := httpapi.New(httpapi.Deps{Svc: svc, Auth: a, Log: log}) // CORS is answered by the HTTP API
	if err != nil {
		return err
	}
	lambda.Start(httpadapter.NewV2(h).ProxyWithContext)
	return nil
}

type startupError struct{ v any }

func (e *startupError) Error() string {
	if s, ok := e.v.(string); ok {
		return s
	}
	return "startup panic"
}
