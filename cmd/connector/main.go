package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/why-xn/kbridge/internal/connector"
	"github.com/why-xn/kbridge/internal/version"
)

func main() {
	configPath := flag.String("config", "", "path to config file")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("kbridge-connector " + version.String())
		return
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	if err := cfg.Validate(); err != nil {
		log.Fatalf("Invalid config: %v", err)
	}

	log.Printf("kbridge-connector starting...")

	// Create context that cancels on interrupt
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Handle shutdown signals
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	a := connector.New(cfg)

	// Run connector in goroutine
	errCh := make(chan error, 1)
	go func() {
		errCh <- a.Run(ctx)
	}()

	// Wait for shutdown signal or error
	select {
	case sig := <-sigCh:
		log.Printf("Received signal %v, shutting down...", sig)
		cancel()
		a.Stop()
	case err := <-errCh:
		if err != nil {
			log.Fatalf("Connector error: %v", err)
		}
	}

	log.Println("kbridge-connector stopped")
}

func loadConfig(configPath string) (*connector.Config, error) {
	// Check for config path from flag or environment variable
	if configPath == "" {
		configPath = os.Getenv("KBRIDGE_CONFIG")
	}

	if configPath != "" {
		return connector.LoadConfig(configPath)
	}

	// Try default config paths
	defaultPaths := []string{
		"configs/connector.yaml",
		"/etc/kbridge/connector.yaml",
	}

	for _, path := range defaultPaths {
		if _, err := os.Stat(path); err == nil {
			return connector.LoadConfig(path)
		}
	}

	// Use defaults with environment overrides if no config file found
	log.Println("No config file found, using defaults with environment overrides")
	return connector.DefaultConfigWithEnv(), nil
}
