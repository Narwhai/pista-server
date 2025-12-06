package models

import "time"

type Song struct {
	ID          int       `json:"id"`
	Path        string    `json:"path"`
	Title       string    `json:"title"`
	Artist      string    `json:"artist"`
	AlbumArtist string    `json:"album_artist"`
	ArtistSort  string    `json:"artist_sort"`
	Artists     string    `json:"artists"` // Semicolon-separated list
	Album       string    `json:"album"`
	Genre       string    `json:"genre"`
	Year        int       `json:"year"`
	TrackNumber int       `json:"track_number"`
	Duration    int       `json:"duration"` // in seconds
	CreatedAt   time.Time `json:"created_at"`
}

type Album struct {
	Name   string `json:"name"`
	Artist string `json:"artist"`
}

type Artist struct {
	Name string `json:"name"`
}
