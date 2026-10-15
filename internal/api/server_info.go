package api

import (
	"net/http"

	"web-music-player/internal/media"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

// APICompatibility describes the HTTP contract, independently of SQLite's
// schema version and the application's dependency/toolchain versions.
// Clients must check both the major version and their required capabilities.
// A compatible version alone does not mean a client is authorized or ready.
type APICompatibility struct {
	Name  string `json:"name"`
	Major int    `json:"major"`
	Minor int    `json:"minor"`
}

// ServerCapabilities reports implemented features, not planned features or
// WebView codec support. The connection/authentication flags remain false
// until their corresponding protocol and enforcement are implemented.
type ServerCapabilities struct {
	ClientRegistration   bool `json:"client_registration"`
	BearerAuthentication bool `json:"bearer_authentication"`
	MediaTickets         bool `json:"media_tickets"`
	ClientOwnedQueues    bool `json:"client_owned_queues"`
	FFprobe              bool `json:"ffprobe"`
	Aubio                bool `json:"aubio"`
}

type ServerInfo struct {
	InstanceID   string             `json:"instance_id"`
	API          APICompatibility   `json:"api"`
	Capabilities ServerCapabilities `json:"capabilities"`
}

// getServerInfo is deliberately read-only and unauthenticated bootstrap
// metadata. An instance ID is not evidence of server trust or authorization.
func (s *Server) getServerInfo(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	instanceID, err := models.GetBackendInstanceID(c.Request.Context(), s.db)
	if err != nil {
		s.logger.Printf("read server information: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server information unavailable"})
		return
	}
	c.JSON(http.StatusOK, ServerInfo{
		InstanceID: instanceID,
		API: APICompatibility{
			Name:  "web-music-player",
			Major: 1,
			Minor: 0,
		},
		Capabilities: ServerCapabilities{
			ClientRegistration:   false,
			BearerAuthentication: false,
			MediaTickets:         false,
			ClientOwnedQueues:    false,
			FFprobe:              media.FFprobeCapability().Available,
			Aubio:                s.aubioAvailable(),
		},
	})
}
