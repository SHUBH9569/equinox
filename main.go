package main

import (
	"context"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// splitAndTrim splits a string by sep and trims whitespace from each part.
func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// Server represents a backend server
type Server struct {
	URL                 *url.URL
	Active              bool
	mu                  sync.RWMutex
	ActiveConnections   atomic.Uint64
	TotalResponseTimeNs atomic.Uint64
	TotalRequests       atomic.Uint64
}

// LoadBalancer interface
type LoadBalancer interface {
	GetNextServer() *Server
}

// --- Round Robin ---
type RoundRobinLoadBalancer struct {
	servers []*Server
	counter atomic.Uint64
}

func NewRoundRobinLoadBalancer(servers []*Server) *RoundRobinLoadBalancer {
	return &RoundRobinLoadBalancer{servers: servers}
}

func (lb *RoundRobinLoadBalancer) GetNextServer() *Server {
	maxAttempts := len(lb.servers)
	for i := 0; i < maxAttempts; i++ {
		index := lb.counter.Add(1) % uint64(len(lb.servers))
		server := lb.servers[index]

		server.mu.RLock()
		isActive := server.Active
		server.mu.RUnlock()

		if isActive {
			return server
		}
	}
	return nil
}

// --- Random ---
type RandomLoadBalancer struct {
	servers []*Server
}

func NewRandomLoadBalancer(servers []*Server) *RandomLoadBalancer {
	return &RandomLoadBalancer{servers: servers}
}

func (lb *RandomLoadBalancer) GetNextServer() *Server {
	var activeServers []*Server
	for _, server := range lb.servers {
		server.mu.RLock()
		if server.Active {
			activeServers = append(activeServers, server)
		}
		server.mu.RUnlock()
	}
	if len(activeServers) == 0 {
		return nil
	}
	randomIndex := time.Now().UnixNano() % int64(len(activeServers))
	return activeServers[randomIndex]
}

// --- Weighted Round Robin ---
type WeightedServer struct {
	*Server
	Weight int
}

type WeightedRoundRobinLoadBalancer struct {
	servers []*WeightedServer
	counter int
	mu      sync.Mutex
}

func NewWeightedRoundRobinLoadBalancer(servers []*WeightedServer) *WeightedRoundRobinLoadBalancer {
	return &WeightedRoundRobinLoadBalancer{servers: servers, counter: -1}
}

func (lb *WeightedRoundRobinLoadBalancer) GetNextServer() *Server {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	for {
		lb.counter = (lb.counter + 1) % len(lb.servers)
		server := lb.servers[lb.counter]
		server.mu.RLock()
		isActive := server.Active
		server.mu.RUnlock()
		if isActive {
			return server.Server
		}
	}
}

// --- Least Connections ---
type LeastConnectionsLoadBalancer struct {
	servers []*Server
}

func NewLeastConnectionsLoadBalancer(servers []*Server) *LeastConnectionsLoadBalancer {
	return &LeastConnectionsLoadBalancer{servers: servers}
}

func (lb *LeastConnectionsLoadBalancer) GetNextServer() *Server {
	var bestServer *Server
	var minConnections uint64 = ^uint64(0)
	for _, server := range lb.servers {
		server.mu.RLock()
		isActive := server.Active
		server.mu.RUnlock()
		if isActive {
			connections := server.ActiveConnections.Load()
			if connections < minConnections {
				minConnections = connections
				bestServer = server
			}
		}
	}
	return bestServer
}

// --- Least Response Time ---
type LeastResponseTimeLoadBalancer struct {
	servers []*Server
}

func NewLeastResponseTimeLoadBalancer(servers []*Server) *LeastResponseTimeLoadBalancer {
	return &LeastResponseTimeLoadBalancer{servers: servers}
}

func (lb *LeastResponseTimeLoadBalancer) GetNextServer() *Server {
	var bestServer *Server
	var minAvgResponseTime float64 = -1.0
	for _, server := range lb.servers {
		server.mu.RLock()
		isActive := server.Active
		server.mu.RUnlock()
		if isActive {
			requests := server.TotalRequests.Load()
			if requests == 0 {
				bestServer = server
				break
			}
			totalTime := server.TotalResponseTimeNs.Load()
			avgResponseTime := float64(totalTime) / float64(requests)
			if minAvgResponseTime == -1.0 || avgResponseTime < minAvgResponseTime {
				minAvgResponseTime = avgResponseTime
				bestServer = server
			}
		}
	}
	return bestServer
}

// --- Health check for backends ---
func healthCheck(servers []*Server, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		log.Println("Performing health checks...")
		for _, server := range servers {
			client := http.Client{Timeout: 5 * time.Second}
			healthURL := server.URL.String() + "/healthz"
			resp, err := client.Get(healthURL)
			if err != nil || resp.StatusCode != http.StatusOK {
				server.mu.Lock()
				server.Active = false
				server.mu.Unlock()
				log.Printf("Server %s is down: %v", healthURL, err)
			} else {
				server.mu.Lock()
				server.Active = true
				server.mu.Unlock()
				log.Printf("Server %s is up", healthURL)
			}
		}
	}
}

// --- Proxy handler ---
// --- Proxy handler ---
func Proxy(lb LoadBalancer) gin.HandlerFunc {
    return func(c *gin.Context) {
        server := lb.GetNextServer()
        if server == nil {
            c.String(http.StatusServiceUnavailable, "No servers available")
            return
        }

        // Metrics and tracking
        server.ActiveConnections.Add(1)
        start := time.Now()
        defer func() {
            server.ActiveConnections.Add(^uint64(0)) // Decrement
            duration := time.Since(start)
            server.TotalResponseTimeNs.Add(uint64(duration.Nanoseconds()))
            server.TotalRequests.Add(1)
        }()

        proxy := httputil.NewSingleHostReverseProxy(server.URL)

        // ✅ THIS IS THE FIX ✅
        // We add a custom Director to rewrite the request path.
        proxy.Director = func(req *http.Request) {
            req.URL.Scheme = server.URL.Scheme
            req.URL.Host = server.URL.Host
            req.Host = server.URL.Host

            // Get the base path of the matched route (e.g., "/roundrobin")
            basePath := strings.Split(c.FullPath(), "/*")[0]
            // Remove this base path from the request's URL path
            req.URL.Path = strings.TrimPrefix(req.URL.Path, basePath)
            if req.URL.Path == "" {
                req.URL.Path = "/"
            }
        }

        proxy.ServeHTTP(c.Writer, c.Request)
    }
}

func main() {
	serversEnv := os.Getenv("SERVERS")
	if serversEnv == "" {
		log.Fatal("SERVERS environment variable not set")
	}
	serverUrls := []string{}
	for _, s := range splitAndTrim(serversEnv, ",") {
		if s != "" {
			serverUrls = append(serverUrls, s)
		}
	}
	servers := make([]*Server, len(serverUrls))
	for i, s := range serverUrls {
		u, err := url.Parse(s)
		if err != nil {
			log.Fatalf("Invalid server URL: %s", s)
		}
		servers[i] = &Server{URL: u, Active: true}
	}

	var weightedServers []*WeightedServer
	if len(servers) == 1 {
		weightedServers = []*WeightedServer{{servers[0], 1}}
	} else {
		weightedServers = []*WeightedServer{
			{servers[0], 3},
			{servers[1], 1},
		}
	}

	go healthCheck(servers, 10*time.Second)

	roundRobinLB := NewRoundRobinLoadBalancer(servers)
	randomLB := NewRandomLoadBalancer(servers)
	weightedLB := NewWeightedRoundRobinLoadBalancer(weightedServers)
	leastConnectionsLB := NewLeastConnectionsLoadBalancer(servers)
	leastResponseTimeLB := NewLeastResponseTimeLoadBalancer(servers)

	router := gin.Default()

	// ✅ Health endpoint for LB itself (needed for Kubernetes probes)
	router.GET("/healthz", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	router.GET("/roundrobin/*any", Proxy(roundRobinLB))
	router.GET("/random/*any", Proxy(randomLB))
	router.GET("/weighted/*any", Proxy(weightedLB))
	router.GET("/leastconnections/*any", Proxy(leastConnectionsLB))
	router.GET("/leastresponsetime/*any", Proxy(leastResponseTimeLB))
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	srv := &http.Server{
		Addr:         ":8083",
		Handler:      router,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		log.Println("🚀 Starting Load Balancer on port 8083")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("❌ Could not listen: %v\n", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("⚠️  Shutdown signal received, exiting...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("❌ Server forced to shutdown: %v", err)
	}
	log.Println("✅ Server exited gracefully")
}
