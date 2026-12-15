package main

import (
	"os"
	"strconv"

	"time"
)

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}

	return fallback
}

func envBool(key string, fallback bool) bool {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}

	parsed, err := strconv.ParseBool(value)
	if err != nil {
		fatalf("invalid %s: %v", key, err)
	}

	return parsed
}

func envInt(key string, fallback int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}

	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 {
		fatalf("invalid %s: must be a non-negative integer", key)
	}

	return parsed
}

func envDuration(key, fallback string) time.Duration {
	value := envOrDefault(key, fallback)

	duration, err := time.ParseDuration(value)
	if err != nil {
		fatalf("invalid %s: %v", key, err)
	}

	return duration
}
