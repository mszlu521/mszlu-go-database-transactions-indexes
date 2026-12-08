package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const currentSchemaVersion = 2

type schemaDriftError struct{ detail string }

func (e schemaDriftError) Error() string { return "schema drift: " + e.detail }

func migrate(ctx context.Context, db *sql.DB) error {
	// DDL may commit implicitly. Keep each step restartable and verify the
	// resulting definition before recording its version.
	if err := verifyReservationTables(ctx, db); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INT UNSIGNED NOT NULL PRIMARY KEY,
		name VARCHAR(100) NOT NULL,
		applied_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
	) ENGINE=InnoDB`); err != nil {
		return fmt.Errorf("create migration ledger: %w", err)
	}
	var newest int
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version),0) FROM schema_migrations").Scan(&newest); err != nil {
		return fmt.Errorf("read newest migration: %w", err)
	}
	if newest > currentSchemaVersion {
		return schemaDriftError{detail: fmt.Sprintf("database version %d is newer than this program supports (%d)", newest, currentSchemaVersion)}
	}
	var recordedName string
	err := db.QueryRowContext(ctx, `SELECT name FROM schema_migrations WHERE version=2`).Scan(&recordedName)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read migration ledger: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		exists, err := hasCreatedAt(ctx, db)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := db.ExecContext(ctx, `ALTER TABLE reservations
				ADD COLUMN created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)`); err != nil {
				return fmt.Errorf("add reservations.created_at: %w", err)
			}
		}
		if err := verifyCreatedAt(ctx, db); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version,name) VALUES (2,'reservation-created-at')`); err != nil {
			return fmt.Errorf("record migration 2: %w", err)
		}
	} else if recordedName != "reservation-created-at" {
		return schemaDriftError{detail: fmt.Sprintf("version 2 is recorded as %q", recordedName)}
	}
	if err := verifyCreatedAt(ctx, db); err != nil {
		return err
	}
	return nil
}

func verifyReservationTables(ctx context.Context, db *sql.DB) error {
	var count int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES
		WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE'
		AND TABLE_NAME IN ('stock','reservations')`).Scan(&count)
	if err != nil {
		return fmt.Errorf("inspect reservation tables: %w", err)
	}
	if count != 2 {
		return schemaDriftError{detail: "stock and reservations must exist before migration"}
	}
	return nil
}

func hasCreatedAt(ctx context.Context, db *sql.DB) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='reservations' AND COLUMN_NAME='created_at'`).Scan(&count)
	return count == 1, err
}

func verifyCreatedAt(ctx context.Context, db *sql.DB) error {
	var columnType, nullable, defaultValue string
	err := db.QueryRowContext(ctx, `SELECT COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE()
		AND TABLE_NAME='reservations' AND COLUMN_NAME='created_at'`).Scan(&columnType, &nullable, &defaultValue)
	if err != nil {
		return schemaDriftError{detail: "reservations.created_at is missing"}
	}
	if columnType != "datetime(6)" || nullable != "NO" || defaultValue != "CURRENT_TIMESTAMP(6)" {
		return schemaDriftError{detail: fmt.Sprintf("reservations.created_at has unexpected definition (%s, nullable=%s, default=%q)", columnType, nullable, defaultValue)}
	}
	return nil
}

func requireCurrentSchema(ctx context.Context, db *sql.DB) error {
	var version int
	err := db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version != currentSchemaVersion {
		return schemaDriftError{detail: fmt.Sprintf("need version %d; run reservation -op migrate", currentSchemaVersion)}
	}
	return verifyCreatedAt(ctx, db)
}
