package main

import (
	"context"
	"log"
	"os"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/api"
	"web-music-player/internal/lastfm"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

func main() {
	// Initialize database
	if err := models.InitDB(); err != nil {
		log.Fatal("Failed to initialize database:", err)
	}

	// Run BPM schema migration (adds bpm/bpm_source columns if missing)
	if err := analyzer.MigrateSchema(models.DB); err != nil {
		log.Fatal("Failed to run BPM migration:", err)
	}

	// Run models schema migration (adds play_count to songs, etc.)
	if err := models.MigrateSchema(models.DB); err != nil {
		log.Fatal("Failed to run models migration:", err)
	}

	r := gin.Default()

	// CORS middleware
	r.Use(func(c *gin.Context) {
		c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization")
		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	})

	api.RegisterRoutes(r)

	// Background Last.fm scrobble queue worker
	workerCtx, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()
	lastfm.NewWorker().Start(workerCtx)

	// Serve frontend static files (later)
	// r.Static("/", "./frontend/dist/frontend/browser")

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Server starting on port %s", port)
	r.Run(":" + port)
}
