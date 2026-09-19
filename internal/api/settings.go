package api

import (
	"net/http"

	"web-music-player/internal/lastfm"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

var sensitiveSettingKeys = map[string]bool{
	lastfm.SettingKeyAPISecret:  true,
	lastfm.SettingKeySessionKey: true,
}

func maskSettingValue(key string, value string) string {
	if !sensitiveSettingKeys[key] || value == "" {
		return value
	}
	const mask = "••••"
	if len(value) <= 4 {
		return mask
	}
	return mask + value[len(value)-4:]
}

func (s *Server) getSettings(c *gin.Context) {
	settings, err := models.GetAllSettingsMapContext(c.Request.Context(), s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	for key, value := range settings {
		settings[key] = maskSettingValue(key, value)
	}
	c.JSON(http.StatusOK, settings)
}

func (s *Server) getSetting(c *gin.Context) {
	setting, err := models.GetSettingContext(c.Request.Context(), s.db, c.Param("key"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if setting == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Setting not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": setting.Key, "value": maskSettingValue(setting.Key, setting.Value)})
}

type putSettingRequest struct {
	Value string `json:"value"`
}

func (s *Server) putSetting(c *gin.Context) {
	var request putSettingRequest
	if err := c.BindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	key := c.Param("key")
	if err := models.SetSettingContext(c.Request.Context(), s.db, key, request.Value); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": key, "value": request.Value})
}

type putSettingsBatchRequest struct {
	Settings map[string]string `json:"settings"`
}

func (s *Server) putSettings(c *gin.Context) {
	var request putSettingsBatchRequest
	if err := c.BindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	if len(request.Settings) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No settings provided"})
		return
	}
	if err := models.SetSettingsContext(c.Request.Context(), s.db, request.Settings); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, request.Settings)
}

func (s *Server) deleteSetting(c *gin.Context) {
	if err := models.DeleteSettingContext(c.Request.Context(), s.db, c.Param("key")); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.Status(http.StatusNoContent)
}
