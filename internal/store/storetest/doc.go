// Package storetest holds the shared store contract tests run against every
// store implementation.
//
// The suite is written once against the store interfaces (no dialect SQL, with
// the single exception of the Infra group, which inspects the schema through the
// whatsmeow handle) and is invoked from the SQLite and Postgres test files:
//
//	func TestStore(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) store.Store { ... })
//	}
//
// Every case gets a fresh, empty, migrated store from the factory. The Postgres
// harness (PostgresDSN) provides a throwaway schema per test; see pg.go for the
// skip and require rules.
package storetest
