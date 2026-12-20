package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/testdb"
)

var storeFixtureTemplate testdb.Template

func TestMain(tests *testing.M) {
	databaseURL := os.Getenv("QCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		os.Exit(tests.Run())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	schema, err := testdb.IsolatePostgres(ctx, databaseURL)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "prepare isolated store test database: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("QCH_TEST_DATABASE_URL", schema.URL); err != nil {
		cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = schema.Close(cleanupContext)
		cleanupCancel()
		fmt.Fprintf(os.Stderr, "configure isolated store test database: %v\n", err)
		os.Exit(1)
	}
	code := tests.Run()
	cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := storeFixtureTemplate.Close(cleanupContext); err != nil {
		fmt.Fprintf(os.Stderr, "clean store fixture template: %v\n", err)
		code = 1
	}
	if err := schema.Close(cleanupContext); err != nil {
		fmt.Fprintf(os.Stderr, "clean isolated store test database: %v\n", err)
		code = 1
	}
	cleanupCancel()
	os.Exit(code)
}

// Only fixtures starting at the current schema use the template. Tests that
// build an old schema from scratch still call testdb.IsolatePostgres directly.
func openIsolatedStore(tb testing.TB, ctx context.Context, configKey string) (*Store, string) {
	tb.Helper()
	baseURL := os.Getenv("QCH_TEST_DATABASE_URL")
	if baseURL == "" {
		tb.Skip("QCH_TEST_DATABASE_URL is not configured")
	}
	clone := os.Getenv("QCH_TEST_STORE_FIXTURE_TEMPLATE") == "1"
	databaseURL, closeDatabase, err := storeFixtureTemplate.Isolate(ctx, baseURL, clone, prepareStoreTemplate)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := closeDatabase(cleanup); err != nil {
			tb.Error(err)
		}
	})
	db, err := OpenWithConfigKey(ctx, databaseURL, true, configKey)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(db.Close)
	return db, databaseURL
}

func prepareStoreTemplate(ctx context.Context, databaseURL string) error {
	db, err := Open(ctx, databaseURL, true)
	if err != nil {
		return err
	}
	db.Close()
	return nil
}
