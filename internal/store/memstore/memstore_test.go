package memstore_test

import (
	"testing"

	"github.com/urea2027-maker/urea-back/internal/store"
	"github.com/urea2027-maker/urea-back/internal/store/memstore"
	"github.com/urea2027-maker/urea-back/internal/store/storetest"
)

func TestContract(t *testing.T) {
	storetest.Run(t, func(*testing.T) store.Store { return memstore.New() })
}
