package carddav_test

// When CALDEV_TEST_DATABASE_URL names a disposable PostgreSQL server, every handler test also
// runs on the real store (see eachStore):
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable \
//	    go test ./internal/carddav/ -v
//
// TestMain creates (and drops at the end) its own database and applies every migration.

import (
	"database/sql"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/enjoys-in/cal-dev/internal/store"
)

// pgStore is the PostgreSQL store, nil when CALDEV_TEST_DATABASE_URL is not set.
var pgStore *store.Store

func TestMain(m *testing.M) {
	raw := os.Getenv("CALDEV_TEST_DATABASE_URL")
	if raw == "" {
		os.Exit(m.Run())
	}
	admin, err := sql.Open("postgres", raw)
	if err != nil {
		log.Fatal(err)
	}
	dbName := fmt.Sprintf("caldev_carddav_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + dbName); err != nil {
		log.Fatal(err)
	}
	code := func() int {
		s, err := openStore(raw, dbName)
		if err != nil {
			log.Print(err)
			return 1
		}
		defer s.Close()
		pgStore = s
		return m.Run()
	}()
	if _, err := admin.Exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE)"); err != nil {
		log.Printf("drop %s: %v", dbName, err)
	}
	admin.Close()
	os.Exit(code)
}

// openStore connects to dbName on the server of raw and applies every migration, as a new
// server does.
func openStore(raw, dbName string) (*store.Store, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(u.Port())
	pass, _ := u.User.Password()
	cfg := &config.DatabaseConfig{
		Host: u.Hostname(), Port: port, User: u.User.Username(), Password: pass, DBName: dbName,
		SSLMode: "disable", Schema: "caldev", MaxOpenConns: 4, MaxIdleConns: 2,
	}
	s, err := store.New(cfg)
	if err != nil {
		return nil, err
	}
	if err := s.PrepareSchema(cfg.SchemaName()); err != nil {
		s.Close()
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		s.Close()
		return nil, fmt.Errorf("no migrations found: %v", err)
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			s.Close()
			return nil, err
		}
		if err := s.RunMigration(string(b)); err != nil {
			s.Close()
			return nil, fmt.Errorf("migration %s: %w", filepath.Base(f), err)
		}
	}
	return s, nil
}
