# Requires make and bash (on Windows: Git Bash with make installed) and Go (see go.mod).
SHELL := bash

GO ?= go
DYNAMODB_ENDPOINT ?= http://localhost:8000

.PHONY: help generate generate-check build lambda test test-dynamo fmt fmt-check vet vuln check \
        run run-dynamo dynamo-local seed-demo clean

help:
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/'

generate: ## Regenerate internal/api from api/openapi.yaml
	$(GO) tool oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml

generate-check: generate ## Fail if the generated code is not up to date with the contract
	git diff --exit-code -- internal/api

build: ## Compile everything
	$(GO) build ./cmd/... ./internal/...

lambda: ## Build the Lambda binary (linux/arm64) into bin/lambda/bootstrap
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -tags lambda.norpc \
		-o bin/lambda/bootstrap ./cmd/lambda

test: ## Unit tests (in-memory store; the DynamoDB tests are skipped)
	$(GO) test ./cmd/... ./internal/...

test-dynamo: ## DynamoDB tests; needs `make dynamo-local` running
	DYNAMODB_ENDPOINT=$(DYNAMODB_ENDPOINT) $(GO) test -count=1 ./internal/store/dynamo/...

fmt: ## Format the code
	$(GO) fmt ./cmd/... ./internal/...

fmt-check: ## Fail if something is not formatted
	@test -z "$$(gofmt -l cmd internal)" || { echo "not formatted:"; gofmt -l cmd internal; exit 1; }

vet: ## go vet
	$(GO) vet ./cmd/... ./internal/...

vuln: ## Known vulnerabilities in dependencies and in the standard library
	$(GO) run golang.org/x/vuln/cmd/govulncheck@latest ./cmd/... ./internal/...

check: fmt-check vet generate-check test vuln ## Everything CI runs, except the DynamoDB tests

run: ## Local server: in-memory data with the demo fleet, http://localhost:8080
	$(GO) run ./cmd/server

dynamo-local: ## DynamoDB Local in Docker on port 8000
	docker compose up -d dynamodb-local

run-dynamo: ## Local server on top of DynamoDB Local (needs `make dynamo-local`)
	STORE=dynamo DYNAMODB_ENDPOINT=$(DYNAMODB_ENDPOINT) DYNAMODB_CREATE_TABLE=1 SEED_DEMO=1 $(GO) run ./cmd/server

seed-demo: ## Load the demo fleet into DynamoDB Local
	$(GO) run ./cmd/seed -endpoint $(DYNAMODB_ENDPOINT) -table urea-local -company white-martins -demo -create-table

clean:
	rm -rf bin
