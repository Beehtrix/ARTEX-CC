package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"
)

func withDatabase(t *testing.T, dsn, name string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func TestOpenExistingUnreachable(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{
		"postgres://qa:qa@127.0.0.1:1/qa?sslmode=disable",
		"postgres://qa:qa@192.0.2.1:5432/qa?sslmode=disable",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		start := time.Now()
		s, err := OpenExisting(ctx, dsn)
		cancel()
		if err == nil {
			s.Close()
			t.Fatalf("%s: connected", dsn)
		}
		if d := time.Since(start); d > ExistingConnectTimeout+2*time.Second {
			t.Errorf("%s: failed after %s, want within the connect timeout", dsn, d)
		}
	}
}

func TestOpenExisting(t *testing.T) {
	s := testDB(t)
	dsn := os.Getenv("ARTEX_TEST_PG")
	ctx := context.Background()

	got, err := OpenExisting(ctx, dsn)
	if err != nil {
		t.Fatalf("migrated database: %v", err)
	}
	got.Close()

	typo := fmt.Sprintf("artex_typo_%d", time.Now().UnixNano())
	if got, err := OpenExisting(ctx, withDatabase(t, dsn, typo)); err == nil {
		got.Close()
		t.Fatal("typo'd database: connected")
	}
	var exists bool
	if err := s.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, typo).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatalf("OpenExisting created database %s", typo)
	}
}

func TestOpenExistingSchemaMismatch(t *testing.T) {
	s := testDB(t)
	ctx := context.Background()
	name := fmt.Sprintf("artex_mismatch_%d", time.Now().UnixNano())
	if _, err := s.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) })
	dsn := withDatabase(t, os.Getenv("ARTEX_TEST_PG"), name)

	check := func(label string, want error) {
		t.Helper()
		got, err := OpenExisting(ctx, dsn)
		if got != nil {
			got.Close()
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", label, err, want)
		}
	}
	check("empty database", ErrSchemaMismatch)

	migrated, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	check("migrated", nil)

	var latest int
	if err := migrated.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	if _, err := migrated.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, 'future', '')`, latest+1); err != nil {
		t.Fatal(err)
	}
	check("ahead", ErrSchemaMismatch)
	if _, err := migrated.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version >= $1`, latest); err != nil {
		t.Fatal(err)
	}
	check("behind", ErrSchemaMismatch)
}
