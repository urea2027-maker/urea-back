package service_test

import (
	"testing"

	"github.com/urea2027-maker/urea-back/internal/service/servicetest"
	"github.com/urea2027-maker/urea-back/internal/store"
	"github.com/urea2027-maker/urea-back/internal/store/memstore"
)

// The business rules, against the in-memory store. The same suite runs against DynamoDB in
// internal/store/dynamo.
func TestRules(t *testing.T) {
	servicetest.Run(t, func(*testing.T) store.Store { return memstore.New() })
}
