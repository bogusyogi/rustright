package main

import (
	"database/sql"

	_ "modernc.org/sqlite"
)

func openStore(file string) (*sql.DB, error) { return sql.Open("sqlite", "file:"+file) }
