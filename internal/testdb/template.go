package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"sync"

	"github.com/jackc/pgx/v5"
)

// Template owns one private, prepared database for the lifetime of a test
// process. Only clones are returned to tests. TestMain must call Close.
type Template struct {
	once    sync.Once
	baseURL string
	name    string
	err     error
}

// Isolate uses a fresh schema unless the runner explicitly enables database
// cloning (requires CREATEDB). prepare must close its connections before it
// returns: PostgreSQL cannot clone a database with active sessions.
func (t *Template) Isolate(ctx context.Context, baseURL string, clone bool, prepare func(context.Context, string) error) (string, func(context.Context) error, error) {
	if !clone {
		schema, err := IsolatePostgres(ctx, baseURL)
		if err != nil {
			return "", nil, err
		}
		return schema.URL, schema.Close, nil
	}
	t.once.Do(func() {
		t.baseURL = baseURL
		var databaseURL string
		databaseURL, t.name, t.err = createDatabase(ctx, baseURL, "")
		if t.err == nil {
			t.err = prepare(ctx, databaseURL)
		}
	})
	if t.err != nil {
		return "", nil, t.err
	}
	if t.baseURL != baseURL {
		return "", nil, fmt.Errorf("fixture template belongs to another database")
	}
	databaseURL, name, err := createDatabase(ctx, baseURL, t.name)
	if err != nil {
		return "", nil, err
	}
	return databaseURL, func(ctx context.Context) error {
		return dropDatabase(ctx, baseURL, name)
	}, nil
}

func (t *Template) Close(ctx context.Context) error {
	if t.name == "" {
		return nil
	}
	return dropDatabase(ctx, t.baseURL, t.name)
}

func createDatabase(ctx context.Context, baseURL, template string) (string, string, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", "", err
	}
	identifier := make([]byte, 8)
	if _, err := rand.Read(identifier); err != nil {
		return "", "", err
	}
	name := "qch_fixture_" + hex.EncodeToString(identifier)
	connection, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return "", "", err
	}
	defer connection.Close(ctx)
	statement := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize()
	if template != "" {
		statement += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	if _, err := connection.Exec(ctx, statement); err != nil {
		return "", "", fmt.Errorf("create isolated fixture database: %w", err)
	}
	parsed.Path = "/" + name
	parsed.RawPath = ""
	query := parsed.Query()
	query.Del("database")
	query.Del("dbname")
	query.Del("search_path") // TestMain's schema belongs to the parent database.
	parsed.RawQuery = query.Encode()
	return parsed.String(), name, nil
}

func dropDatabase(ctx context.Context, baseURL, name string) error {
	connection, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return err
	}
	defer connection.Close(ctx)
	_, err = connection.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize())
	return err
}
