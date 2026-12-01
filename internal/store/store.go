// Package store owns the PostgreSQL schema and transactional collection state.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/bwmarrin/snowflake"
	"github.com/lib/pq"
)

//go:embed migrations/*.sql
var migrations embed.FS

var errPGVersion = errors.New("需要 PostgreSQL 16 或以上版本")

const DefaultTopic = "llm-agent"

type Store struct {
	DB  *sql.DB
	IDs *snowflake.Node
}

// Migrate serializes schema changes and records each file in the same transaction as its SQL.
func Migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(71902844001)"); err != nil {
		return err
	}
	var version int
	if err = tx.QueryRowContext(ctx, "SHOW server_version_num").Scan(&version); err != nil {
		return err
	}
	if version < 160000 {
		return errPGVersion
	}
	if _, err = tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS glean_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		return err
	}
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	for _, name := range files {
		var applied bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM glean_migrations WHERE name=$1)", name).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, string(body)); err != nil {
			return fmt.Errorf("迁移 %s %w", name, err)
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO glean_migrations (name) VALUES ($1)", name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DBError exposes a diagnostic code without connection strings, query parameters or row contents.
func DBError(err error) string {
	var pg *pq.Error
	if errors.As(err, &pg) {
		return "数据库错误 SQLSTATE " + string(pg.Code)
	}
	if errors.Is(err, context.Canceled) {
		return "操作已取消"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "找不到对应记录"
	}
	if errors.Is(err, errPGVersion) {
		return errPGVersion.Error()
	}
	return "数据库操作失败，请检查连接、权限和迁移状态"
}
