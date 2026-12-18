//go:build integration

package integration

import (
	"fmt"
	"os"

	"github.com/user/go-frontol-loader/pkg/models"
)

// getTestDBConfig returns database config for tests
// Only TEST_DB_* is read: schema-changing tests must never reach a real DB_* database.
func getTestDBConfig() *models.Config {
	// Default values for Docker test container
	cfg := &models.Config{
		DBHost:     getEnvOrDefault("TEST_DB_HOST", "localhost"),
		DBPort:     getEnvOrDefaultInt("TEST_DB_PORT", 5433), // Port 5433 for test container
		DBUser:     getEnvOrDefault("TEST_DB_USER", "frontol_user"),
		DBPassword: getEnvOrDefault("TEST_DB_PASSWORD", "test_password"),
		DBName:     getEnvOrDefault("TEST_DB_NAME", "kassa_db_test"),
		DBSSLMode:  "disable",
	}

	return cfg
}

func getEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvOrDefaultInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		var result int
		if _, err := fmt.Sscanf(value, "%d", &result); err == nil {
			return result
		}
	}
	return defaultValue
}
