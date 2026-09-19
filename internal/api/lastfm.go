package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"web-music-player/internal/jobs"
	"web-music-player/internal/lastfm"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

// TODO: the Last.fm endpoints (and the rest of the API) have no authentication;
// on a non-localhost deployment anyone who can reach the API could trigger
// scrobbles as the connected user.

func (s *Server) getLastfmStatus(c *gin.Context) {
	config, err := lastfm.LoadConfigContext(c.Request.Context(), s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"configured": config.Configured(),
		"connected":  config.Connected(),
		"enabled":    config.Enabled,
		"username":   config.Username,
	})
}

func (s *Server) getLastfmAuthURL(c *gin.Context) {
	config, err := lastfm.LoadConfigContext(c.Request.Context(), s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	url, err := lastfm.AuthURL(config, c.Query("callback"))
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

func (s *Server) postLastfmAuth(c *gin.Context) {
	var request lastfmAuthRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.Token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token is required"})
		return
	}

	config, err := lastfm.LoadConfigContext(c.Request.Context(), s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	sessionKey, username, err := lastfm.ExchangeTokenContext(c.Request.Context(), config, request.Token)
	if errors.Is(err, lastfm.ErrNotConfigured) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	if err := models.SetSettingsContext(c.Request.Context(), s.db, map[string]string{
		lastfm.SettingKeySessionKey: sessionKey,
		lastfm.SettingKeyUsername:   username,
		lastfm.SettingKeyEnabled:    "true",
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"username": username})
}

func (s *Server) deleteLastfmAuth(c *gin.Context) {
	for _, key := range []string{
		lastfm.SettingKeySessionKey,
		lastfm.SettingKeyUsername,
		lastfm.SettingKeyEnabled,
	} {
		if err := models.DeleteSettingContext(c.Request.Context(), s.db, key); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	c.Status(http.StatusNoContent)
}

type lastfmSongRequest struct {
	SongID int `json:"song_id"`
}

func (s *Server) postLastfmNowPlaying(c *gin.Context) {
	var request lastfmSongRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.SongID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "song_id is required"})
		return
	}
	config, err := lastfm.LoadConfigContext(c.Request.Context(), s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !config.Active() {
		c.JSON(http.StatusOK, gin.H{"status": "inactive"})
		return
	}
	song, err := models.GetSongByIDContext(c.Request.Context(), s.db, request.SongID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if song == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "song not found"})
		return
	}
	payload, err := lastfm.PayloadForSongContext(c.Request.Context(), s.db, *song)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}

	job, err := s.jobs.SubmitTask(jobs.KindNowPlaying, func(ctx context.Context) error {
		scrobbler, err := lastfm.NewScrobbler(config)
		if err != nil {
			return err
		}
		return scrobbler.UpdateNowPlaying(ctx, payload)
	})
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, jobs.ErrTaskCapacity) {
			status = http.StatusTooManyRequests
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "ok", "job_id": job.ID})
}

type lastfmScrobbleRequest struct {
	SongID   int   `json:"song_id"`
	PlayedAt int64 `json:"played_at"`
}

func (s *Server) postLastfmScrobble(c *gin.Context) {
	var request lastfmScrobbleRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.SongID <= 0 || request.PlayedAt <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "song_id and played_at are required"})
		return
	}
	config, err := lastfm.LoadConfigContext(c.Request.Context(), s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !config.Active() {
		c.JSON(http.StatusOK, gin.H{"status": "inactive"})
		return
	}
	song, err := models.GetSongByIDContext(c.Request.Context(), s.db, request.SongID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if song == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "song not found"})
		return
	}
	if err := lastfm.EnqueueContext(c.Request.Context(), s.db, *song, time.Unix(request.PlayedAt, 0).UTC()); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"status": "queued"})
}
