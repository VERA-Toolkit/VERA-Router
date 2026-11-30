// SPDX-License-Identifier: Apache-2.0

// Command vera-router-maintain is the explicit maintenance entry point for the
// VERA-Router PostgreSQL schema. Normal Router startup must never migrate; run
// this command with -migrate before admitting traffic, and use -check only to
// verify the schema without changing it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/VERA-Toolkit/VERA-Router/internal/pgstore"
)

const dsnEnv = "VERA_ROUTER_PG_DSN"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("vera-router-maintain", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	migrate := fs.Bool("migrate", false, "apply pending Router schema migrations")
	check := fs.Bool("check", false, "verify database connection and Router schema version and format")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*migrate && !*check {
		fmt.Fprintln(os.Stderr, "usage: vera-router-maintain (-migrate|-check)")
		fmt.Fprintf(os.Stderr, "the PostgreSQL DSN is read from %s\n", dsnEnv)
		return 2
	}

	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		fmt.Fprintf(os.Stderr, "%s is not set\n", dsnEnv)
		return 2
	}

	pool, err := pgstore.NewPool(dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid config: %v\n", err)
		return 2
	}
	defer pool.Close()

	ctx := context.Background()
	if err := pool.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "connect: %s: %v\n", classify(err), err)
		return 1
	}

	switch {
	case *migrate:
		if err := pool.Migrate(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "migrate: %s: %v\n", classify(err), err)
			return 1
		}
		fmt.Fprintln(os.Stdout, "schema is up to date")
	case *check:
		if err := pool.Check(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "check: %s: %v\n", classify(err), err)
			return 1
		}
		fmt.Fprintln(os.Stdout, "ready: connection, schema version and format verified")
	}
	return 0
}

func classify(err error) string {
	switch {
	case errors.Is(err, pgstore.ErrSchemaVersionMismatch):
		return "schema-version-mismatch"
	case errors.Is(err, pgstore.ErrFormatMismatch):
		return "format-mismatch"
	case errors.Is(err, pgstore.ErrPermissionDenied):
		return "permission-denied"
	case errors.Is(err, pgstore.ErrNotMigrated):
		return "not-migrated"
	case errors.Is(err, pgstore.ErrConnect):
		return "connect-failed"
	case errors.Is(err, pgstore.ErrInvalidConfig):
		return "invalid-config"
	default:
		return "error"
	}
}
