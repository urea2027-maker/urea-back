package dynamo_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/urea2027-maker/urea-back/internal/service/servicetest"
	"github.com/urea2027-maker/urea-back/internal/store"
	"github.com/urea2027-maker/urea-back/internal/store/dynamo"
	"github.com/urea2027-maker/urea-back/internal/store/storetest"
)

// These tests need a DynamoDB: set DYNAMODB_ENDPOINT=http://localhost:8000 and run DynamoDB Local
// (`make dynamo-local`, or the amazon/dynamodb-local image). Without it they are skipped, and CI
// always sets it.
func newTable(t *testing.T) (*dynamodb.Client, string) {
	t.Helper()
	endpoint := os.Getenv("DYNAMODB_ENDPOINT")
	if endpoint == "" {
		t.Skip("DYNAMODB_ENDPOINT is not set")
	}
	client := dynamodb.New(dynamodb.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(endpoint),
		Credentials: credentials.NewStaticCredentialsProvider("local", "local", ""),
	})
	table := fmt.Sprintf("urea-test-%d", time.Now().UnixNano())
	ctx := context.Background()
	if err := dynamo.CreateTable(ctx, client, table); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = client.DeleteTable(ctx, &dynamodb.DeleteTableInput{TableName: aws.String(table)}) })
	return client, table
}

func TestContract(t *testing.T) {
	client, table := newTable(t)
	storetest.Run(t, func(*testing.T) store.Store { return dynamo.New(client, table) })
}

// The business rules, against DynamoDB: same suite as the in-memory store.
func TestRules(t *testing.T) {
	client, table := newTable(t)
	servicetest.Run(t, func(*testing.T) store.Store { return dynamo.New(client, table) })
}
