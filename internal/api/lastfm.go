package api

import (
	"errors"
	"log"
	"net/http"
	"time"

	"web-music-player/internal/lastfm"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

// TODO: the Last.fm endpoints (and the rest of the API) have no authentication;
// on a non-localhost deployment anyone who can reach the API could trigger
// scrobbles as the connected user.

// GET /api/lastfm/status — connection state; never exposes secrets.
func getLastfmStatus(c *gin.Context) {
	cfg, err := lastfm.LoadConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"configured": cfg.Configured(),
		"connected":  cfg.Connected(),
		"enabled":    cfg.Enabled,
		"username":   cfg.Username,
	})
}

// GET /api/lastfm/auth-url?callback=... — builds the Last.fm authorization URL.
func getLastfmAuthURL(c *gin.Context) {
	cfg, err := lastfm.LoadConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	url, err := lastfm.AuthURL(cfg, c.Query("callback"))
	if errors.Is(err, lastfm.ErrNotConfigured) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"url": url})
}

type lastfmAuthRequest struct {
	Token string `json:"token"`
}

// POST /api/lastfm/auth — exchanges an authorized token for a session key.
func postLastfmAuth(c *gin.Context) {
	var req lastfmAuthRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token is required"})
		return
	}

	cfg, err := lastfm.LoadConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	sessionKey, username, err := lastfm.ExchangeToken(cfg, req.Token)
	if errors.Is(err, lastfm.ErrNotConfigured) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}

	if err := models.SetSettings(map[string]string{
		lastfm.SettingKeySessionKey: sessionKey,
		lastfm.SettingKeyUsername:   username,
		// Connecting is the explicit opt-in to scrobbling.
		lastfm.SettingKeyEnabled: "true",
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"username": username})
}

// DELETE /api/lastfm/auth — disconnects Last.fm and drops stored credentials.
func deleteLastfmAuth(c *gin.Context) {
	for _, key := range []string{
		lastfm.SettingKeySessionKey,
		lastfm.SettingKeyUsername,
		lastfm.SettingKeyEnabled,
	} {
		if err := models.DeleteSetting(key); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	c.Status(http.StatusNoContent)
}

type lastfmSongRequest struct {
	SongID int `json:"song_id"`
}

// POST /api/lastfm/now-playing — updates the user's now-playing track.
// Fire-and-forget: the update is sent asynchronously.
func postLastfmNowPlaying(c *gin.Context) {
	var req lastfmSongRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.SongID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "song_id is required"})
		return
	}

	cfg, err := lastfm.LoadConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !cfg.Active() {
		c.JSON(http.StatusOK, gin.H{"status": "inactive"})
		return
	}

	song, err := models.GetSongByID(req.SongID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if song == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "song not found"})
		return
	}

	payload, err := lastfm.PayloadForSong(*song)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}

	go func() {
		scrobbler, err := lastfm.NewScrobbler(cfg)
		if err != nil {
			log.Printf("lastfm now-playing: %v", err)
			return
		}
		if err := scrobbler.UpdateNowPlaying(payload); err != nil {
			log.Printf("lastfm now-playing: %v", err)
		}
	}()

	c.JSON(http.StatusAccepted, gin.H{"status": "ok"})
}

type lastfmScrobbleRequest struct {
	SongID   int   `json:"song_id"`
	PlayedAt int64 `json:"played_at"`
}

// POST /api/lastfm/scrobble — queues a scrobble for background submission.
func postLastfmScrobble(c *gin.Context) {
	var req lastfmScrobbleRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.SongID <= 0 || req.PlayedAt <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "song_id and played_at are required"})
		return
	}

	cfg, err := lastfm.LoadConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !cfg.Active() {
		c.JSON(http.StatusOK, gin.H{"status": "inactive"})
		return
	}

	song, err := models.GetSongByID(req.SongID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if song == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "song not found"})
		return
	}

	if err := lastfm.Enqueue(*song, time.Unix(req.PlayedAt, 0).UTC()); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"status": "queued"})
}
