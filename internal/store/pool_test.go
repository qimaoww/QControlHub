package store

import (
	"context"
	"net/url"
	"os"

	"github.com/qimaoww/qcontrolhub/internal/certificates"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/testdb"
	"testing"
	"time"
)

func TestDatabasePoolConfig(t *testing.T) {
	for _, test := range []struct {
		name, dsn string
		max, min  int32
	}{
		{"defaults", "postgresql://localhost/test", 20, 2},
		{"URI overrides", "postgresql://localhost/test?pool_max_conns=7&pool_min_conns=3", 7, 3},
		{"keyword overrides", "host=localhost dbname=test pool_max_conns=8 pool_min_conns=0", 8, 0},
		{"small pool", "postgresql://localhost/test?pool_max_conns=1", 1, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			config, err := databasePoolConfig(test.dsn)
			if err != nil {
				t.Fatal(err)
			}
			if config.MaxConns != test.max || config.MinConns != test.min {
				t.Fatalf("pool = %d/%d, want %d/%d", config.MaxConns, config.MinConns, test.max, test.min)
			}
			if config.MaxConnLifetime != 30*time.Minute || config.MaxConnIdleTime != 5*time.Minute || config.HealthCheckPeriod != 30*time.Second {
				t.Fatal("established timeout defaults changed")
			}
		})
	}
	config, err := databasePoolConfig("postgresql://localhost/test?pool_max_conn_lifetime=10m&pool_max_conn_idle_time=2m&pool_health_check_period=10s&pool_min_idle_conns=3")
	if err != nil || config.MaxConnLifetime != 10*time.Minute || config.MaxConnIdleTime != 2*time.Minute || config.HealthCheckPeriod != 10*time.Second || config.MinIdleConns != 3 {
		t.Fatalf("explicit timeouts/idle reserve not honored: %v", err)
	}
	for _, query := range []string{"pool_max_conns=0", "pool_min_conns=-1", "pool_max_conns=1&pool_min_conns=2", "pool_min_idle_conns=21", "pool_health_check_period=0s", "pool_max_conn_idle_time=-1s"} {
		if _, err := databasePoolConfig("postgresql://localhost/test?" + query); err == nil {
			t.Errorf("invalid pool settings accepted: %s", query)
		}
	}
}

func singleConnectionStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	database := os.Getenv("QCH_TEST_DATABASE_URL")
	if database == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	schema, err := testdb.IsolatePostgres(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := schema.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(schema.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	q.Set("pool_min_conns", "0")
	u.RawQuery = q.Encode()
	db, err := OpenWithConfigKey(ctx, u.String(), true, testEncryptionKey("small-pool"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, ctx
}

func TestSingleConnectionMaintenance(t *testing.T) {
	db, ctx := singleConnectionStore(t)
	node, _ := enrollTaskTestAgent(t, ctx, db)
	qualityHeartbeat(t, db, ctx, node.ID)
	if _, err := db.SetIPQualitySchedule(ctx, node.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := db.QueueDueIPQualityChecks(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	tasks, err := db.ListTasks(ctx, node.ID, 10)
	if err != nil || len(tasks) != 1 || tasks[0].Action != core.ActionIPQuality {
		t.Fatalf("scheduled tasks: %+v %v", tasks, err)
	}
	owner := certificateOwnerContext(ctx, "token_worker")
	_, key, err := certificates.NewKey("ecdsa256")
	if err != nil {
		t.Fatal(err)
	}
	account, err := db.CreateCertificateAccount(owner, core.CertificateAccount{Name: "worker", Kind: "acme", CA: "letsencrypt-staging"}, certificates.ACMEAccount{Key: key})
	if err != nil {
		t.Fatal(err)
	}
	item, err := db.CreateACMECertificate(owner, core.Certificate{Name: "worker", Domains: []string{"worker.example.test"}, Method: "dns-manual", AccountID: account.ID, KeyType: "ecdsa256"})
	if err != nil {
		t.Fatal(err)
	}
	orders, err := db.CertificateOrders(owner, item.ID)
	if err != nil || len(orders) != 1 {
		t.Fatalf("orders: %+v %v", orders, err)
	}
	if err := db.ContinueCertificateOrder(owner, item.ID, orders[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := db.RunCertificateMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	orders, err = db.CertificateOrders(owner, item.ID)
	if err != nil || len(orders) != 1 || orders[0].Status != "canceled" {
		t.Fatalf("cancellation: %+v %v", orders, err)
	}
	locked, release, err := db.TryLockSubStoreOperation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := db.CreateSubStoreSyncTarget(locked, "single-connection"); err != nil {
		t.Fatal(err)
	}
}
