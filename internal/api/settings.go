package api

import (
	"net/http"

	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

// GET /api/settings — returns all settings as a key→value map
func getSettings(c *gin.Context) {
	m, err := models.GetAllSettingsMap()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, m)
}

// GET /api/settings/:key — returns a single setting
func getSetting(c *gin.Context) {
	key := c.Param("key")

	s, err := models.GetSetting(key)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if s == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Setting not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"key": s.Key, "value": s.Value})
}

type putSettingRequest struct {
	Value string `json:"value"`
}

// PUT /api/settings/:key — upserts a single setting
func putSetting(c *gin.Context) {
	key := c.Param("key")

	var req putSettingRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	if err := models.SetSetting(key, req.Value); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"key": key, "value": req.Value})
}

type putSettingsBatchRequest struct {
	Settings map[string]string `json:"settings"`
}

// PUT /api/settings — upserts multiple settings at once
func putSettings(c *gin.Context) {
	var req putSettingsBatchRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	if len(req.Settings) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No settings provided"})
		return
	}

	if err := models.SetSettings(req.Settings); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, req.Settings)
}

// DELETE /api/settings/:key — deletes a single setting
func deleteSetting(c *gin.Context) {
	key := c.Param("key")

	if err := models.DeleteSetting(key); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.Status(http.StatusNoContent)
}
