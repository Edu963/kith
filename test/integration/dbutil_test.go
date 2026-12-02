//go:build integration

package integration

import (
	"database/sql"

	"go.mau.fi/util/dbutil"
)

func wrapDB(db *sql.DB) (*dbutil.Database, error) { return dbutil.NewWithDB(db, "sqlite") }
