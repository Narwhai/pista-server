package models

import (
	"database/sql"

	_ "github.com/mattn/go-sqlite3"
)

var DB *sql.DB

func InitDB() error {
	var err error
	DB, err = sql.Open("sqlite3", "data/music.db")
	if err != nil {
		return err
	}

	schema := `
	CREATE TABLE IF NOT EXISTS songs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		path TEXT UNIQUE NOT NULL,
		title TEXT,
		artist TEXT,
		album_artist TEXT,
		artist_sort TEXT,
		artists TEXT,
		album TEXT,
		genre TEXT,
		year INTEGER,
		track_number INTEGER,
		duration INTEGER,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_artist ON songs(artist);
	CREATE INDEX IF NOT EXISTS idx_album_artist ON songs(album_artist);
	CREATE INDEX IF NOT EXISTS idx_artist_sort ON songs(artist_sort);
	CREATE INDEX IF NOT EXISTS idx_album ON songs(album);
	CREATE INDEX IF NOT EXISTS idx_title ON songs(title);
	`
	_, err = DB.Exec(schema)
	return err
}
