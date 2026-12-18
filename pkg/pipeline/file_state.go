package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"

	"github.com/user/go-frontol-loader/pkg/ftp"
)

func hashLocalFile(path string) (string, error) {
	// #nosec G304 -- path is derived from controlled LOCAL_DIR paths.
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read file for hash: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// finalizeFile помечает файл на FTP как обработанный.
func finalizeFile(ctx context.Context, ftpClient ftp.FTPClient, remotePath string, logger *slog.Logger) error {
	if err := ftpClient.MarkFileAsProcessed(remotePath); err != nil {
		logger.ErrorContext(ctx, "Failed to mark file as processed",
			"file", remotePath,
			"error", err.Error(),
			"event", "mark_processed_error",
		)
		return fmt.Errorf("failed to mark file as processed: %w", err)
	}

	logger.DebugContext(ctx, "File marked as processed",
		"file", remotePath,
		"event", "file_marked_processed",
	)
	return nil
}
