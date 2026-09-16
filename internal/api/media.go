package api

import (
	"net/http"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/media"

	"github.com/gin-gonic/gin"
)

// MediaCapabilities describes optional tools, not a requirement to play music.
type MediaCapabilities struct {
	FFprobe media.ToolCapability `json:"ffprobe"`
	Aubio   media.ToolCapability `json:"aubio"`
}

func getMediaCapabilities(c *gin.Context) {
	c.JSON(http.StatusOK, MediaCapabilities{
		FFprobe: media.FFprobeCapability(),
		Aubio:   analyzer.AubioCapability(),
	})
}
