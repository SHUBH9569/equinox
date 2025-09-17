package main

import (
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		if len(os.Args) < 2 {
			log.Fatal("Please provide a port number to run the server on or set PORT env variable.")
		}
		port = os.Args[1]
	}

	router := gin.Default()

	// ✅ Health check endpoint for backend
	router.GET("/healthz", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	// Main application endpoint
	router.GET("/", func(c *gin.Context) {
		fmt.Printf("Request received by server on port %s\n", port)
		c.String(http.StatusOK, fmt.Sprintf("Hello from server on port %s!", port))
	})

	log.Printf("Starting backend server on port %s...", port)
	log.Fatal(router.Run(":" + port))
}
