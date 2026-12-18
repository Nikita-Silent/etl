// Package migrate provides database migration utilities using golang-migrate.
package migrate

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"strconv"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file" // file:// для cmd/migrate -path
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL driver

	"github.com/user/go-frontol-loader/pkg/models"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrator handles database migrations
type Migrator struct {
	db      *sql.DB
	migrate *migrate.Migrate
	dbName  string
}

// NewMigrator creates a Migrator using the migrations embedded in the binary.
func NewMigrator(cfg *models.Config) (*Migrator, error) {
	source, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("failed to create migration source: %w", err)
	}
	return newMigrator(cfg, func(driver database.Driver) (*migrate.Migrate, error) {
		return migrate.NewWithInstance("iofs", source, cfg.DBName, driver)
	})
}

// NewMigratorFromPath creates a Migrator using migration files from filesystem path
func NewMigratorFromPath(cfg *models.Config, migrationsPath string) (*Migrator, error) {
	return newMigrator(cfg, func(driver database.Driver) (*migrate.Migrate, error) {
		return migrate.NewWithDatabaseInstance("file://"+migrationsPath, cfg.DBName, driver)
	})
}

func newMigrator(cfg *models.Config, build func(database.Driver) (*migrate.Migrate, error)) (*Migrator, error) {
	db, err := openTargetDatabase(cfg)
	if err != nil {
		return nil, err
	}
	closeDB := func(stage string) {
		if closeErr := db.Close(); closeErr != nil {
			slog.Warn("Failed to close database after "+stage+" error", "error", closeErr.Error())
		}
	}

	driver, err := postgres.WithInstance(db, &postgres.Config{})
	if err != nil {
		closeDB("driver")
		return nil, fmt.Errorf("failed to create postgres driver: %w", err)
	}
	m, err := build(driver)
	if err != nil {
		closeDB("migrate init")
		return nil, fmt.Errorf("failed to create migrate instance: %w", err)
	}
	return &Migrator{db: db, migrate: m, dbName: cfg.DBName}, nil
}

// Close closes the migrator and releases resources
func (m *Migrator) Close() error {
	sourceErr, dbErr := m.migrate.Close()
	if sourceErr != nil {
		return fmt.Errorf("failed to close source: %w", sourceErr)
	}
	if dbErr != nil {
		return fmt.Errorf("failed to close database: %w", dbErr)
	}
	return nil
}

// Up runs all pending migrations
func (m *Migrator) Up() error {
	err := m.migrate.Up()
	if err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("failed to run migrations: %w", err)
	}
	return nil
}

// Down rolls back all migrations
func (m *Migrator) Down() error {
	err := m.migrate.Down()
	if err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("failed to rollback migrations: %w", err)
	}
	return nil
}

// Steps runs n migrations (positive = up, negative = down)
func (m *Migrator) Steps(n int) error {
	err := m.migrate.Steps(n)
	if err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("failed to run migration steps: %w", err)
	}
	return nil
}

// Force sets migration version without running migrations
func (m *Migrator) Force(version int) error {
	return m.migrate.Force(version)
}

// Drop drops all tables in the database
func (m *Migrator) Drop() error {
	return m.migrate.Drop()
}

// Status returns migration status information
type Status struct {
	Version uint
	Dirty   bool
	Error   error
}

// GetStatus returns current migration status
func (m *Migrator) GetStatus() Status {
	version, dirty, err := m.migrate.Version()
	return Status{
		Version: version,
		Dirty:   dirty,
		Error:   err,
	}
}

// databaseDSN builds a URL DSN with every part escaped, so passwords with
// '#', '@', '/' or '%' survive.
func databaseDSN(cfg *models.Config, dbName string) string {
	q := url.Values{}
	q.Set("sslmode", cfg.DBSSLMode)
	timeout := int(math.Ceil(cfg.EffectiveDBConnectTimeout().Seconds()))
	q.Set("connect_timeout", strconv.Itoa(max(timeout, 1)))
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(cfg.DBUser, cfg.DBPassword),
		Host:     net.JoinHostPort(cfg.DBHost, strconv.Itoa(cfg.DBPort)),
		Path:     "/" + dbName,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func openAndPing(dsn string) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			slog.Warn("Failed to close database after ping error", "error", closeErr.Error())
		}
		return nil, err
	}
	return db, nil
}

func hasSQLState(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// openTargetDatabase connects to DB_NAME. The maintenance database "postgres"
// is touched only when DB_NAME does not exist yet.
func openTargetDatabase(cfg *models.Config) (*sql.DB, error) {
	dsn := databaseDSN(cfg, cfg.DBName)
	db, err := openAndPing(dsn)
	if err == nil {
		return db, nil
	}
	if !hasSQLState(err, "3D000") { // invalid_catalog_name
		return nil, fmt.Errorf("failed to connect to database %q: %w", cfg.DBName, err)
	}
	if err := createDatabase(cfg); err != nil {
		return nil, err
	}
	db, err = openAndPing(dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database %q after creating it: %w", cfg.DBName, err)
	}
	return db, nil
}

func createDatabase(cfg *models.Config) error {
	hint := fmt.Sprintf("create database %q beforehand (owned by %q) or grant CREATEDB to %q",
		cfg.DBName, cfg.DBUser, cfg.DBUser)
	db, err := openAndPing(databaseDSN(cfg, "postgres"))
	if err != nil {
		return fmt.Errorf("database %q does not exist and maintenance database \"postgres\" is not reachable to create it: %w; %s",
			cfg.DBName, err, hint)
	}
	defer func() {
		if err := db.Close(); err != nil {
			slog.Warn("Failed to close database", "error", err.Error())
		}
	}()

	slog.Info("Creating database", "database", cfg.DBName, "event", "db_create")
	_, err = db.Exec("CREATE DATABASE " + pgx.Identifier{cfg.DBName}.Sanitize())
	switch {
	case err == nil:
		slog.Info("Database created successfully", "database", cfg.DBName, "event", "db_created")
	case hasSQLState(err, "42P04"), hasSQLState(err, "23505"):
		// Another process created it between our connect attempt and CREATE:
		// duplicate_database, or unique_violation on pg_database when both CREATEs overlap.
		slog.Info("Database already created concurrently", "database", cfg.DBName, "event", "db_exists")
	case hasSQLState(err, "42501"): // insufficient_privilege
		return fmt.Errorf("database %q does not exist and user %q may not create it: %w; %s",
			cfg.DBName, cfg.DBUser, err, hint)
	default:
		return fmt.Errorf("failed to create database %q: %w", cfg.DBName, err)
	}
	return nil
}
