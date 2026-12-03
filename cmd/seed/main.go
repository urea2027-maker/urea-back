// Command seed loads a fleet into DynamoDB: the demo fleet for local development, or a real one from
// a JSON file. There is no admin screen yet to create drivers, vehicles and trips, so this is how
// they get in. See docs/runbook.md.
//
//	go run ./cmd/seed -endpoint http://localhost:8000 -table urea-local -company white-martins -demo
//	go run ./cmd/seed -table urea-prod -company white-martins -file fleet.json -yes
//
// It overwrites items with the same id (orders included), so do not run it on a company in use.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/urea2027-maker/urea-back/internal/seeddata"
	"github.com/urea2027-maker/urea-back/internal/store"
	"github.com/urea2027-maker/urea-back/internal/store/dynamo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run() error {
	table := flag.String("table", os.Getenv("TABLE_NAME"), "DynamoDB table (or TABLE_NAME)")
	company := flag.String("company", "", "company slug, e.g. white-martins")
	file := flag.String("file", "", "JSON file with the fleet (see docs/runbook.md)")
	demo := flag.Bool("demo", false, "load the demo fleet (local development)")
	endpoint := flag.String("endpoint", os.Getenv("DYNAMODB_ENDPOINT"), "DynamoDB endpoint; set it for DynamoDB Local")
	create := flag.Bool("create-table", false, "create the table first (local development only)")
	yes := flag.Bool("yes", false, "confirm writing to the real AWS table")
	forceDemo := flag.Bool("force-demo", false, "allow the demo fleet in a real AWS table (do not)")
	flag.Parse()

	switch {
	case *table == "":
		return fmt.Errorf("-table is required")
	case !store.ValidCompany(*company):
		return fmt.Errorf("-company must be a slug like white-martins")
	case *demo == (*file != ""):
		return fmt.Errorf("use exactly one of -demo or -file")
	case *endpoint == "" && !*yes:
		return fmt.Errorf("this writes to the real table %q in AWS; add -yes to confirm", *table)
	case *demo && *endpoint == "" && !*forceDemo:
		return fmt.Errorf("the demo fleet is fictitious data; it is only allowed on a local endpoint")
	case *create && *endpoint == "":
		return fmt.Errorf("-create-table is only for a local endpoint; the real table is created by the CDK stack")
	}

	fleet := seeddata.Demo()
	if *file != "" {
		var err error
		if fleet, err = seeddata.Load(*file); err != nil {
			return err
		}
	}

	ctx := context.Background()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	if *endpoint != "" && os.Getenv("AWS_ACCESS_KEY_ID") == "" {
		cfg.Credentials = credentials.NewStaticCredentialsProvider("local", "local", "")
	}
	client := dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) {
		if *endpoint != "" {
			o.BaseEndpoint = aws.String(*endpoint)
		}
	})
	if *create {
		if err := dynamo.CreateTable(ctx, client, *table); err != nil {
			return err
		}
	}
	if err := seeddata.Apply(ctx, dynamo.New(client, *table), *company, fleet); err != nil {
		return err
	}
	fmt.Printf("loaded %d drivers, %d vehicles, %d trips, %d orders into %s / %s\n",
		len(fleet.Drivers), len(fleet.Vehicles), len(fleet.Trips), len(fleet.Orders), *table, *company)
	return nil
}
