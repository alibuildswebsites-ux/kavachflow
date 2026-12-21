package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func main() {
	databaseURL := os.Getenv("MIGRATOR_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("DATABASE_URL")
	}
	if databaseURL == "" {
		fatal(errors.New("MIGRATOR_DATABASE_URL or DATABASE_URL is required"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := platform.NewPostgresStore(ctx, databaseURL)
	if err != nil {
		fatal(err)
	}
	defer store.Close()
	root := getenv("KAVACHFLOW_DATABASE_DIR", "infrastructure/database")
	files := []string{filepath.Join(root, "schema.sql")}
	migrations, err := filepath.Glob(filepath.Join(root, "migrations", "*.sql"))
	if err != nil {
		fatal(err)
	}
	sort.Strings(migrations)
	files = append(files, migrations...)
	for _, file := range files {
		script, err := os.ReadFile(file)
		if err != nil {
			fatal(fmt.Errorf("read %s: %w", file, err))
		}
		if err := store.ApplySQL(ctx, string(script)); err != nil {
			fatal(fmt.Errorf("apply %s: %w", file, err))
		}
		fmt.Printf("applied %s\n", file)
	}
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
