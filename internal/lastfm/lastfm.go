// Package lastfm implements Last.fm scrobbling integration: configuration,
// the gobble-fm client wrapper, the scrobble queue, and the background worker.
package lastfm

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"web-music-player/internal/models"

	fm "github.com/twoscott/gobble-fm/lastfm"
	"github.com/twoscott/gobble-fm/session"
)

// Settings keys used by the Last.fm integration.
const (
	SettingKeyAPIKey     = "lastfm_api_key"
	SettingKeyAPISecret  = "lastfm_api_secret"
	SettingKeySessionKey = "lastfm_session_key"
	SettingKeyUsername   = "lastfm_username"
	SettingKeyEnabled    = "lastfm_enabled"
)

// enabledValue is the only SettingKeyEnabled value that activates scrobbling.
// Connect writes it explicitly; "unset" never implies enabled.
const enabledValue = "true"

// MinScrobbleDurationSeconds: Last.fm rejects tracks that are not strictly
// longer than 30 seconds.
const MinScrobbleDurationSeconds = 30

const clientTimeoutSeconds = 10

// ErrNotConfigured is returned when API key/secret settings are missing.
var ErrNotConfigured = errors.New("last.fm API key and secret are not configured")

// ErrNotActive is returned when scrobbling is not connected and enabled.
var ErrNotActive = errors.New("last.fm scrobbling is not connected and enabled")

// Config holds the Last.fm integration settings.
type Config struct {
	APIKey     string
	APISecret  string
	SessionKey string
	Username   string
	Enabled    bool
}

// Configured reports whether the user's API credentials are present.
func (c Config) Configured() bool { return c.APIKey != "" && c.APISecret != "" }

// Connected reports whether a Last.fm session key has been authorized.
func (c Config) Connected() bool { return c.SessionKey != "" }

// Active reports whether scrobbles/now-playing updates should be sent.
func (c Config) Active() bool { return c.Configured() && c.Connected() && c.Enabled }

// LoadConfig reads the Last.fm settings from the settings table.
func LoadConfig() (Config, error) {
	m, err := models.GetAllSettingsMap()
	if err != nil {
		return Config{}, fmt.Errorf("failed to load settings: %w", err)
	}
	return Config{
		APIKey:     m[SettingKeyAPIKey],
		APISecret:  m[SettingKeyAPISecret],
		SessionKey: m[SettingKeySessionKey],
		Username:   m[SettingKeyUsername],
		Enabled:    m[SettingKeyEnabled] == enabledValue,
	}, nil
}

func newClient(cfg Config) *session.Client {
	c := session.NewClientWithTimeout(cfg.APIKey, cfg.APISecret, clientTimeoutSeconds)
	if cfg.SessionKey != "" {
		c.SetSessionKey(cfg.SessionKey)
	}
	return c
}

// AuthURL builds the Last.fm web-auth URL that redirects back to callbackURL
// with an authorized ?token= after the user approves the app.
func AuthURL(cfg Config, callbackURL string) (string, error) {
	if !cfg.Configured() {
		return "", ErrNotConfigured
	}
	if callbackURL == "" {
		return "", errors.New("callback URL is required")
	}
	return newClient(cfg).AuthCallbackURL(callbackURL), nil
}

// ExchangeToken trades an authorized token for a session key and username.
func ExchangeToken(cfg Config, token string) (sessionKey, username string, err error) {
	if !cfg.Configured() {
		return "", "", ErrNotConfigured
	}
	if token == "" {
		return "", "", errors.New("token is required")
	}
	s, err := newClient(cfg).Auth.Session(token)
	if err != nil {
		return "", "", fmt.Errorf("last.fm session exchange failed: %w", err)
	}
	return s.Key, s.Name, nil
}

// TrackPayload is the Last.fm-facing snapshot of a played track.
// PlayedAt is the playback start time; it is zero for now-playing updates.
type TrackPayload struct {
	Artist      string
	Track       string
	Album       string
	AlbumArtist string
	TrackNumber int
	Duration    int // seconds
	PlayedAt    time.Time
}

// ScrobbleOutcome is the per-track result of a scrobble submission.
type ScrobbleOutcome struct {
	Ignored bool
	Reason  string
}

// Scrobbler abstracts the gobble-fm client for testability.
type Scrobbler interface {
	UpdateNowPlaying(p TrackPayload) error
	ScrobbleBatch(payloads []TrackPayload) ([]ScrobbleOutcome, error)
}

type gobbleScrobbler struct {
	client *session.Client
}

// NewScrobbler builds a Scrobbler from the given config.
func NewScrobbler(cfg Config) (Scrobbler, error) {
	if !cfg.Active() {
		return nil, ErrNotActive
	}
	return gobbleScrobbler{client: newClient(cfg)}, nil
}

func (g gobbleScrobbler) UpdateNowPlaying(p TrackPayload) error {
	_, err := g.client.Track.UpdateNowPlaying(fm.UpdateNowPlayingParams{
		Artist:      p.Artist,
		Track:       p.Track,
		Album:       p.Album,
		AlbumArtist: p.AlbumArtist,
		TrackNumber: p.TrackNumber,
		Duration:    fm.DurationSeconds(p.Duration),
	})
	if err != nil {
		return fmt.Errorf("last.fm updateNowPlaying failed: %w", err)
	}
	return nil
}

func (g gobbleScrobbler) ScrobbleBatch(payloads []TrackPayload) ([]ScrobbleOutcome, error) {
	if len(payloads) == 0 {
		return nil, errors.New("no scrobbles to submit")
	}
	params := make(fm.ScrobbleMultiParams, len(payloads))
	for i, p := range payloads {
		params[i] = fm.ScrobbleParams{
			Artist:      p.Artist,
			Track:       p.Track,
			Time:        p.PlayedAt,
			Album:       p.Album,
			AlbumArtist: p.AlbumArtist,
			TrackNumber: p.TrackNumber,
			Duration:    fm.DurationSeconds(p.Duration),
		}
	}
	res, err := g.client.Track.ScrobbleMulti(params)
	if err != nil {
		return nil, fmt.Errorf("last.fm scrobble failed: %w", err)
	}
	if len(res.Scrobbles) != len(payloads) {
		return nil, fmt.Errorf("last.fm returned %d scrobble results for %d submitted tracks",
			len(res.Scrobbles), len(payloads))
	}
	outcomes := make([]ScrobbleOutcome, len(res.Scrobbles))
	for i, s := range res.Scrobbles {
		if s.Ignored.Code != fm.ScrobbleNotIgnored {
			outcomes[i] = ScrobbleOutcome{Ignored: true, Reason: s.Ignored.Message()}
		}
	}
	return outcomes, nil
}

// PayloadForSong builds the Last.fm payload for a song. It returns an error
// when the song lacks a known duration or metadata (title, primary artist).
// Multiple primary artists are joined with " & " (Last.fm convention, e.g.
// "Armand Hammer & The Alchemist"); featured artists are omitted.
func PayloadForSong(song models.Song) (TrackPayload, error) {
	if song.Duration == nil || *song.Duration <= 0 {
		return TrackPayload{}, fmt.Errorf("song %d has unknown duration; cannot submit to last.fm", song.ID)
	}
	if song.Title == "" {
		return TrackPayload{}, fmt.Errorf("song %d has no title", song.ID)
	}
	if len(song.PrimaryArtists) == 0 {
		return TrackPayload{}, fmt.Errorf("song %d (%s) has no primary artists", song.ID, song.Title)
	}

	albumArtists, err := models.GetArtistsByAlbumID(song.AlbumID)
	if err != nil {
		return TrackPayload{}, fmt.Errorf("failed to load album artists for song %d: %w", song.ID, err)
	}

	return TrackPayload{
		Artist:      joinArtistNames(song.PrimaryArtists),
		Track:       song.Title,
		Album:       song.Album,
		AlbumArtist: joinArtistNames(albumArtists),
		TrackNumber: song.TrackNumber,
		Duration:    *song.Duration,
	}, nil
}

func joinArtistNames(artists []models.Artist) string {
	names := make([]string, len(artists))
	for i, a := range artists {
		names[i] = a.Name
	}
	return strings.Join(names, " & ")
}
